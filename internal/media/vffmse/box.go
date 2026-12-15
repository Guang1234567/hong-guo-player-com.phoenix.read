package vffmse

import "encoding/binary"

// box 描述一个顶层 MP4 盒的类型与字节区间（[start, end)）。
type box struct {
	typ   string
	start int
	end   int
}

// scanTopBoxes 遍历字节流的顶层 MP4 盒，返回各盒类型与区间。
// 仅解析顶层层级；嵌套盒（moov 内 trak 等）不下钻。size=1 取 64 位 largesize；
// size=0 表示到文件尾。
func scanTopBoxes(data []byte) []box {
	var out []box
	off := 0
	for off+8 <= len(data) {
		size := binary.BigEndian.Uint32(data[off : off+4])
		typ := string(data[off+4 : off+8])
		header := 8
		switch {
		case size == 1: // 64 位扩展长度
			if off+16 > len(data) {
				break
			}
			size = uint32(binary.BigEndian.Uint64(data[off+8 : off+16]))
			header = 16
		case size == 0: // 到文件尾
			size = uint32(len(data) - off)
		}
		if size < uint32(header) || off+int(size) > len(data) {
			break
		}
		out = append(out, box{typ: typ, start: off, end: off + int(size)})
		off += int(size)
	}
	return out
}

// collectBoxes 按给定类型顺序挑选顶层盒，拼接其字节内容返回。
func collectBoxes(data []byte, types ...string) []byte {
	want := make(map[string]bool, len(types))
	for _, t := range types {
		want[t] = true
	}
	var out []byte
	for _, b := range scanTopBoxes(data) {
		if want[b.typ] {
			out = append(out, data[b.start:b.end]...)
		}
	}
	return out
}

// findTopBox 在 data 顶层盒中按类型查找，返回盒区间指针；未找到返回 nil。
func findTopBox(data []byte, typ string) *box {
	boxes := scanTopBoxes(data)
	for i := range boxes {
		if boxes[i].typ == typ {
			return &boxes[i]
		}
	}
	return nil
}

// boxPayload 返回盒去掉自身 header（8 或 16 字节 largesize）后的内容字节。
func boxPayload(data []byte, b box) []byte {
	size := binary.BigEndian.Uint32(data[b.start : b.start+4])
	hdr := 8
	if size == 1 {
		hdr = 16
	}
	return data[b.start+hdr : b.end]
}

// trunSample 描述 trun 内一个样本的解码时长与呈现偏移（composition time offset）。
type trunSample struct {
	duration  uint32
	ctsOffset int64
}

// parseTrun 解析 trun 盒 payload：返回样本数与逐样本 duration / ctsOffset。
// 缺失的 duration 记 0；data_offset / first_sample_flags / sample_size / sample_flags
// 按 flags 位跳过。version 1 的 cts 为有符号 32 位。
func parseTrun(payload []byte) (count int, samples []trunSample) {
	if len(payload) < 8 {
		return 0, nil
	}
	version := payload[0]
	flags := uint32(payload[1])<<16 | uint32(payload[2])<<8 | uint32(payload[3])
	off := 4
	count = int(binary.BigEndian.Uint32(payload[off : off+4]))
	off += 4
	if flags&0x000001 != 0 {
		off += 4 // data_offset
	}
	if flags&0x000004 != 0 {
		off += 4 // first_sample_flags
	}
	samples = make([]trunSample, 0, count)
	for i := 0; i < count; i++ {
		var s trunSample
		if flags&0x000100 != 0 {
			s.duration = binary.BigEndian.Uint32(payload[off : off+4])
			off += 4
		}
		if flags&0x000200 != 0 {
			off += 4 // sample_size
		}
		if flags&0x000400 != 0 {
			off += 4 // sample_flags
		}
		if flags&0x000800 != 0 {
			raw := binary.BigEndian.Uint32(payload[off : off+4])
			off += 4
			if version == 1 {
				s.ctsOffset = int64(int32(raw))
			} else {
				s.ctsOffset = int64(raw)
			}
		}
		samples = append(samples, s)
	}
	return count, samples
}

// fragTimeline 描述一个 traf（单轨）在一片 moof 内的解码时间线（刻度，未换算秒）。
type fragTimeline struct {
	baseDecode      int64   // tfdt baseMediaDecodeTime（本片该轨解码基准刻度）
	sampleCount     int     // trun 样本数
	firstDur        uint32  // 首样本解码时长刻度
	firstCtsOffset  int64   // 首样本 composition offset 刻度
	lastDecodeDelta int64   // 末样本相对 tfdt 的累计解码偏移刻度
	trunFlags       uint32  // trun flags 原始位（诊断 duration/offset 来源）
	tfhdDefDur      uint32  // tfhd default_sample_duration（诊断用）
}

// parseFragTimelines 遍历 fragment 字节内全部 moof，逐 traf 汇总解码时间线。一片可含
// 多个 moof，单 sb 混装 moof 内可有视频/音频两个 traf。
func parseFragTimelines(frag []byte) []fragTimeline {
	var out []fragTimeline
	for _, moof := range scanTopBoxes(frag) {
		if moof.typ != "moof" {
			continue
		}
		out = append(out, parseMoofTrafs(boxPayload(frag, moof))...)
	}
	return out
}

// parseTfhd 解析 tfhd 盒 payload，取出 default_sample_duration / default_sample_size。
// 字段按 flags 位顺序跳过：base-data-offset(0x01,8B)、sample-description-index(0x02,4B)、
// default-sample-duration(0x04)、default-sample-size(0x08)、default-sample-flags(0x10)。
func parseTfhd(payload []byte) (defDur, defSize uint32) {
	if len(payload) < 8 {
		return 0, 0
	}
	flags := uint32(payload[1])<<16 | uint32(payload[2])<<8 | uint32(payload[3])
	off := 4 // track_ID
	if off+4 > len(payload) {
		return 0, 0
	}
	off += 4
	if flags&0x000001 != 0 {
		off += 8 // base_data_offset
	}
	if flags&0x000002 != 0 {
		off += 4 // sample_description_index
	}
	if flags&0x000004 != 0 && off+4 <= len(payload) {
		defDur = binary.BigEndian.Uint32(payload[off : off+4])
		off += 4
	}
	if flags&0x000008 != 0 && off+4 <= len(payload) {
		defSize = binary.BigEndian.Uint32(payload[off : off+4])
	}
	return defDur, defSize
}

// parseMoofTrafs 遍历 moof 内全部 traf（单 sb 混装一片可有视频/音频两个 traf），
// 逐轨解析 tfdt 基准与 trun 样本时间线。
func parseMoofTrafs(moof []byte) []fragTimeline {
	var out []fragTimeline
	for _, traf := range scanTopBoxes(moof) {
		if traf.typ != "traf" {
			continue
		}
		trafPayload := boxPayload(moof, traf)
		t := fragTimeline{}
		var defDur uint32
		if tfhd := findTopBox(trafPayload, "tfhd"); tfhd != nil {
			defDur, _ = parseTfhd(boxPayload(trafPayload, *tfhd))
			t.tfhdDefDur = defDur
		}
		if tfdt := findTopBox(trafPayload, "tfdt"); tfdt != nil {
			_, t.baseDecode = parseTfdt(boxPayload(trafPayload, *tfdt))
		}
		if tr := findTopBox(trafPayload, "trun"); tr != nil {
			trPayload := boxPayload(trafPayload, *tr)
			if len(trPayload) >= 4 {
				t.trunFlags = uint32(trPayload[1])<<16 | uint32(trPayload[2])<<8 | uint32(trPayload[3])
			}
			count, samples := parseTrun(trPayload)
			t.sampleCount = count
			if count > 0 {
				first := samples[0].duration
				if first == 0 {
					first = defDur
				}
				t.firstDur = first
				t.firstCtsOffset = samples[0].ctsOffset
				var acc int64
				for _, s := range samples {
					d := int64(s.duration)
					if d == 0 {
						d = int64(defDur)
					}
					acc += d
				}
				t.lastDecodeDelta = acc
			}
		}
		out = append(out, t)
	}
	return out
}

// parseTfdt 解析 tfdt 盒 payload：返回 version 与 baseMediaDecodeTime。
// version 0 为 32 位、version 1 为 64 位无符号刻度。
func parseTfdt(payload []byte) (version byte, base int64) {
	if len(payload) < 4 {
		return 0, 0
	}
	version = payload[0]
	if version == 1 {
		if len(payload) < 12 {
			return version, 0
		}
		base = int64(binary.BigEndian.Uint64(payload[4:12]))
	} else {
		if len(payload) < 8 {
			return version, 0
		}
		base = int64(binary.BigEndian.Uint32(payload[4:8]))
	}
	return version, base
}

// rewriteFragGlobalTfdt 分片写出后的全局轴回写：遍历全部 moof，每个 moof 内按 traf 出现
// 顺序取 bases[轨序号]（与 outStreams 顺序同源，avformat 按流序写 traf）叠加到该 traf 的
// tfdt baseMediaDecodeTime。trun 帧相对偏移、ctts、mdat 一律不动，只平移整片基准，片内节奏
// 不变。bases 长度不足时多余 traf 保持原样。
//
// 分轨依据：单 sb 混装一片内含 video/audio 两个 traf，两轨 timescale 不同，基准按轨序号各自
// 取自身 tb 刻度，不能共用同一整数；双 sb 每片单轨，bases 只含一键。
func rewriteFragGlobalTfdt(frag []byte, bases []int64) []byte {
	out := append([]byte(nil), frag...)
	for _, moof := range scanTopBoxes(out) {
		if moof.typ != "moof" {
			continue
		}
		mp := boxPayload(out, moof)
		rail := 0
		for _, traf := range scanTopBoxes(mp) {
			if traf.typ != "traf" {
				continue
			}
			if rail >= len(bases) {
				rail++
				continue
			}
			base := bases[rail]
			rail++
			tp := boxPayload(mp, traf)
			tfdt := findTopBox(tp, "tfdt")
			if tfdt == nil {
				continue
			}
			payload := boxPayload(tp, *tfdt)
			if len(payload) < 4 {
				continue
			}
			if payload[0] == 1 {
				cur := int64(binary.BigEndian.Uint64(payload[4:12]))
				binary.BigEndian.PutUint64(payload[4:12], uint64(cur+base))
			} else {
				cur := int64(binary.BigEndian.Uint32(payload[4:8]))
				binary.BigEndian.PutUint32(payload[4:8], uint32(cur+base))
			}
		}
	}
	return out
}

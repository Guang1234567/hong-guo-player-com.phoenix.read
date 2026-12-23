package media

// 明文 MP4 样本表解析 + 双轨 fMP4 组包，命名对齐上游 frontend/src/media/cencMp4.ts。
//
// 样本表解析复用成熟库 github.com/Eyevinn/mp4ff：输入是后端 ffmpeg -c copy
// +faststart 产出的**明文渐进式 MP4**（moov 内含完整 stbl 样本表，sample entry
// 已是 hvc1/avc1/mp4a，无 sinf）；解密由 ffmpeg 完成，本模块不碰 CENC/AES。
// 输出供 MSE：每轨一个 init 段（ftyp+moov），每个 GOP 段一个 moof+mdat，
// 视频 / 音频按视频关键帧边界对齐。fMP4 init/media 组包仍为本模块手写（已验证）。
//
// 与上游 TS 的链路差异：上游直连浏览器需在本地做 CENC-AES-CTR 解密，因此保留
// mimeCodec/encrypted/ivSize/iv/subsamples、sinf 剥离与 senc 解析；本模块处于后端
// 明文链路（ffmpeg 已解密），这些字段不再需要，故省略。

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/Eyevinn/mp4ff/mp4"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// 数据模型上提到中立包 mp4box；这里用类型别名保留 media 包内既有命名，散落引用无需改动。
type (
	SubsampleRange = mp4box.SubsampleRange
	Mp4Sample      = mp4box.Mp4Sample
	ParsedTrack    = mp4box.ParsedTrack
	GopSegment     = mp4box.GopSegment
	ParsedMp4      = mp4box.ParsedMp4
)

// --- moov / 样本表解析（mp4ff） -------------------------------------------

// ParseMoov 解析 MP4 的 moov 样本表；buf 可为完整文件字节，也可为截到 moov 末尾的
// 前缀+补拉字节。先用 locateMoov 定位 moov 子盒，再用 mp4ff DecodeMoov 单独解码该盒，
// 不解 mdat（按需回源场景手里只有 moov 一段）。
func ParseMoov(buf []byte) (*ParsedMp4, error) {
	moovStart, moovSize, ok := locateMoov(buf)
	if !ok {
		return nil, errors.New("moov box not found")
	}
	moovBytes := buf[moovStart : moovStart+moovSize]
	hdr, err := mp4.DecodeHeader(bytes.NewReader(moovBytes))
	if err != nil {
		return nil, err
	}
	moovBox, err := mp4.DecodeMoov(hdr, moovStart, bytes.NewReader(moovBytes[hdr.Hdrlen:]))
	if err != nil {
		return nil, err
	}
	moov, _ := moovBox.(*mp4.MoovBox)
	if moov == nil {
		return nil, errors.New("moov box not found")
	}

	out := &ParsedMp4{}
	if moov.Mvhd != nil {
		out.MvhdTimescale = moov.Mvhd.Timescale
		if out.MvhdTimescale > 0 {
			out.DurationSec = float64(moov.Mvhd.Duration) / float64(out.MvhdTimescale)
		}
		if mb, err := boxBytes(moov.Mvhd); err == nil {
			out.MvhdBox = mb
		}
	}

	for _, t := range moov.Traks {
		track, err := parseTrack(t)
		if err != nil || track == nil {
			continue
		}
		if track.Type == "video" && out.VideoTrack == nil {
			out.VideoTrack = track
		} else if track.Type == "audio" && out.AudioTrack == nil {
			out.AudioTrack = track
		}
	}

	if out.VideoTrack == nil || len(out.VideoTrack.Samples) == 0 {
		return nil, errors.New("no video track parsed")
	}
	if out.VideoTrack.Timescale > 0 {
		if d := float64(out.VideoTrack.Duration) / float64(out.VideoTrack.Timescale); d > out.DurationSec {
			out.DurationSec = d
		}
	}
	out.Segments = buildGopSegments(out.VideoTrack, out.AudioTrack)
	return out, nil
}

// parseTrack 把 mp4ff 的 TrakBox 转成内部 ParsedTrack；非 vide/soun 轨返回 nil。
func parseTrack(t *mp4.TrakBox) (*ParsedTrack, error) {
	if t.Tkhd == nil || t.Mdia == nil || t.Mdia.Hdlr == nil || t.Mdia.Mdhd == nil || t.Mdia.Minf == nil {
		return nil, errors.New("tkhd/mdia/hdlr/mdhd/minf missing")
	}

	kind := ""
	switch t.Mdia.Hdlr.HandlerType {
	case "vide":
		kind = "video"
	case "soun":
		kind = "audio"
	default:
		return nil, nil
	}

	stbl := t.Mdia.Minf.Stbl
	if stbl == nil || stbl.Stsz == nil {
		return nil, errors.New("stbl/stsz missing")
	}
	nr := stbl.Stsz.GetNrSamples()
	if nr == 0 {
		return nil, errors.New("no samples in track")
	}

	samples, err := t.GetSampleData(1, nr)
	if err != nil {
		return nil, err
	}
	sizes := make([]uint32, nr)
	for i, s := range samples {
		sizes[i] = s.Size
	}
	offsets, err := sampleOffsets(stbl, sizes)
	if err != nil {
		return nil, err
	}
	// 上游 TS 行为：缺 stss 时把所有样本视为同步样本（syncSet.fill(1)）。
	// mp4ff 在无 stss 时默认非 sync，这里显式对齐。
	noStss := stbl.Stss == nil

	// --- 加密元数据：识别 encv/enca，剥离 sinf，取 tenc 默认 IV 长度 ---
	encrypted := false
	ivSize := byte(8)
	var cleanedEntry mp4.Box

	if stbl.Stsd != nil && len(stbl.Stsd.Children) > 0 {
		switch e := stbl.Stsd.Children[0].(type) {
		case *mp4.VisualSampleEntryBox:
			if e.Type() == "encv" {
				encrypted = true
				if e.Sinf != nil && e.Sinf.Schi != nil && e.Sinf.Schi.Tenc != nil {
					if v := e.Sinf.Schi.Tenc.DefaultPerSampleIVSize; v != 0 {
						ivSize = v
					}
				}
				_, _ = e.RemoveEncryption() // 剔 sinf，fourcc 改回 frma 原始格式
			}
			cleanedEntry = e
		case *mp4.AudioSampleEntryBox:
			if e.Type() == "enca" {
				encrypted = true
				if e.Sinf != nil && e.Sinf.Schi != nil && e.Sinf.Schi.Tenc != nil {
					if v := e.Sinf.Schi.Tenc.DefaultPerSampleIVSize; v != 0 {
						ivSize = v
					}
				}
				_, _ = e.RemoveEncryption()
			}
			cleanedEntry = e
		}
	}

	// stbl 内的 senc 盒：mp4ff 先只读不解析，需用 tenc IV 长度二次解析出 IV/subsamples。
	var senc *mp4.SencBox
	for _, c := range stbl.Children {
		if c.Type() == "senc" {
			if sb, ok := c.(*mp4.SencBox); ok {
				senc = sb
				break
			}
		}
	}
	if encrypted && senc != nil {
		_ = senc.ParseReadBox(ivSize, stbl.Saiz)
	}

	ms := make([]Mp4Sample, nr)
	var dts uint64
	for i, s := range samples {
		ms[i] = Mp4Sample{
			Index:     i,
			Offset:    offsets[i],
			Size:      s.Size,
			Dts:       dts,
			CtsOffset: s.CompositionTimeOffset,
			Duration:  s.Dur,
			IsSync:    noStss || s.IsSync(),
		}
		if encrypted && senc != nil {
			if i < len(senc.IVs) {
				ms[i].IV = append([]byte(nil), senc.IVs[i]...)
			}
			if i < len(senc.SubSamples) {
				for _, sp := range senc.SubSamples[i] {
					ms[i].Subsamples = append(ms[i].Subsamples, SubsampleRange{
						Clear:     sp.BytesOfClearData,
						Encrypted: sp.BytesOfProtectedData,
					})
				}
			}
		}
		dts += uint64(s.Dur)
	}

	var mediaHdr mp4.Box
	if kind == "video" {
		mediaHdr = t.Mdia.Minf.Vmhd
	} else {
		mediaHdr = t.Mdia.Minf.Smhd
	}

	tkhdBox, _ := boxBytes(t.Tkhd)
	mdhdBox, _ := boxBytes(t.Mdia.Mdhd)
	hdlrBox, _ := boxBytes(t.Mdia.Hdlr)
	mediaHeaderBox, _ := boxBytes(mediaHdr)
	cleanStsdBox, _ := boxBytes(stbl.Stsd)
	// 加密轨：用剥离 sinf 后的明文 sample entry 重新包 stsd 整盒。
	if cleanedEntry != nil {
		wrapped := &mp4.StsdBox{Version: 0, Flags: 0, SampleCount: 1, Children: []mp4.Box{cleanedEntry}}
		if b, err := boxBytes(wrapped); err == nil {
			cleanStsdBox = b
		}
	}

	return &ParsedTrack{
		ID:             t.Tkhd.TrackID,
		Type:           kind,
		Timescale:      t.Mdia.Mdhd.Timescale,
		Duration:       t.Mdia.Mdhd.Duration,
		Encrypted:      encrypted,
		IVSize:         ivSize,
		TkhdBox:        tkhdBox,
		MdhdBox:        mdhdBox,
		HdlrBox:        hdlrBox,
		MediaHeaderBox: mediaHeaderBox,
		CleanStsdBox:   cleanStsdBox,
		Samples:        ms,
		StssPresent:    !noStss,
	}, nil
}

// sampleOffsets 依据 stsc + stco/co64 + stsz 累加出每个样本在文件内的绝对偏移。
func sampleOffsets(stbl *mp4.StblBox, sizes []uint32) ([]uint64, error) {
	var chunkOff []uint64
	switch {
	case stbl.Stco != nil:
		for _, c := range stbl.Stco.ChunkOffset {
			chunkOff = append(chunkOff, uint64(c))
		}
	case stbl.Co64 != nil:
		chunkOff = append(chunkOff, stbl.Co64.ChunkOffset...)
	default:
		return nil, errors.New("no stco/co64 box")
	}
	if stbl.Stsc == nil {
		return nil, errors.New("no stsc box")
	}

	offsets := make([]uint64, len(sizes))
	cursor := 0
	entries := stbl.Stsc.Entries
	for ei, e := range entries {
		nextFirstChunk := uint32(len(chunkOff) + 1)
		if ei+1 < len(entries) {
			nextFirstChunk = entries[ei+1].FirstChunk
		}
		for ch := e.FirstChunk; ch < nextFirstChunk && int(ch-1) < len(chunkOff); ch++ {
			off := chunkOff[ch-1]
			for k := uint32(0); k < e.SamplesPerChunk && cursor < len(sizes); k++ {
				offsets[cursor] = off
				off += uint64(sizes[cursor])
				cursor++
			}
		}
	}
	return offsets, nil
}

// locateMoov 在 prefix 字节里按顶层盒顺序定位 moov，返回其起始偏移与尺寸（对齐前端 locateMoovBox）。
// 尺寸全程按 64 位解析：size==1 读 +8 起的 largesize（支持超过 4GB 的大盒）；size==0 表示盒延伸到缓冲末尾。
func locateMoov(buf []byte) (start, size uint64, ok bool) {
	pos := 0
	for pos+8 <= len(buf) {
		sz := uint64(binary.BigEndian.Uint32(buf[pos:]))
		typ := string(buf[pos+4 : pos+8])
		hdr := 8
		switch {
		case sz == 1: // 64-bit 大盒：真实大小存放在 type 之后的 largesize 字段
			if pos+16 > len(buf) {
				return 0, 0, false
			}
			sz = binary.BigEndian.Uint64(buf[pos+8:])
			hdr = 16
		case sz == 0: // 顶层盒延伸到文件（此处按缓冲）末尾
			sz = uint64(len(buf) - pos)
		}
		if sz < uint64(hdr) {
			return 0, 0, false
		}
		if typ == "moov" {
			return uint64(pos), sz, true
		}
		next := uint64(pos) + sz
		if next >= uint64(len(buf)) {
			break
		}
		pos = int(next)
	}
	return 0, 0, false
}

// boxBytes 把库盒序列化回完整字节，供 init 段原样复用。
func boxBytes(b mp4.Box) ([]byte, error) {
	if b == nil {
		return nil, nil
	}
	var buf bytes.Buffer
	if err := b.Encode(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// buildGopSegments 按视频关键帧分组到约 2.5s 一段，并把音频样本游标推到段末对齐。
func buildGopSegments(video, audio *ParsedTrack) []GopSegment {
	if video == nil || len(video.Samples) == 0 {
		return nil
	}
	keyIndices := []int{}
	for i, s := range video.Samples {
		if s.IsSync || i == 0 {
			keyIndices = append(keyIndices, i)
		}
	}

	const targetDurSec = 2.5
	var segs []GopSegment
	k := 0
	audioCursor := 0
	aSamples := []Mp4Sample{}
	aScale := uint32(1)
	if audio != nil {
		aSamples = audio.Samples
		aScale = audio.Timescale
	}

	for k < len(keyIndices) {
		vStart := keyIndices[k]
		startSec := float64(video.Samples[vStart].Dts) / float64(video.Timescale)
		nextK := k + 1
		for nextK < len(keyIndices) {
			candSec := float64(video.Samples[keyIndices[nextK]].Dts) / float64(video.Timescale)
			if candSec-startSec >= targetDurSec {
				break
			}
			nextK++
		}
		vEnd := len(video.Samples)
		if nextK < len(keyIndices) {
			vEnd = keyIndices[nextK]
		}
		lastV := video.Samples[vEnd-1]
		endSec := float64(lastV.Dts+uint64(lastV.Duration)) / float64(video.Timescale)

		aStart := audioCursor
		if nextK >= len(keyIndices) {
			audioCursor = len(aSamples)
		} else {
			for audioCursor < len(aSamples) && float64(aSamples[audioCursor].Dts)/float64(aScale) < endSec {
				audioCursor++
			}
		}
		aEnd := audioCursor

		// 段内字节区间（对齐上游 minByte/maxByte，maxByte inclusive）。
		var minByte, maxByte uint64
		hasRange := false
		addToRange := func(s *Mp4Sample) {
			if !hasRange || s.Offset < minByte {
				minByte = s.Offset
			}
			if end := s.Offset + uint64(s.Size) - 1; end > maxByte {
				maxByte = end
			}
			hasRange = true
		}
		for i := vStart; i < vEnd; i++ {
			addToRange(&video.Samples[i])
		}
		for i := aStart; i < aEnd; i++ {
			addToRange(&aSamples[i])
		}
		if !hasRange {
			minByte, maxByte = 0, 0
		}

		segs = append(segs, GopSegment{
			Index:      len(segs),
			StartSec:   startSec,
			EndSec:     endSec,
			VideoStart: vStart,
			VideoEnd:   vEnd,
			AudioStart: aStart,
			AudioEnd:   aEnd,
			MinByte:    minByte,
			MaxByte:    maxByte,
		})
		k = nextK
	}
	return segs
}

// --- fMP4 组包 -------------------------------------------------------------

// BuildMediaSegment 委托中立包 mp4box 组片；保留 media 包内既有调用命名。
// BuildInitSegment 同样位于中立包 mp4box（*ParsedTrack 方法）。
func BuildMediaSegment(trackID, seqNum uint32, samples []Mp4Sample, payloads [][]byte) []byte {
	return mp4box.BuildMediaSegment(trackID, seqNum, samples, payloads)
}

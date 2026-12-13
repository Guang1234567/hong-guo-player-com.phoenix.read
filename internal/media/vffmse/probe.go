package vffmse

import (
	"io"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// StreamStat 单条轨的读包统计（demux-only 探针用）：核对绑定、流表、包大小、
// 关键帧与时间基读数是否正确，为后续切段粒度与 fMP4 分片封装摸底。
type StreamStat struct {
	Packets   int
	Bytes     int64
	KeyFrames int
	FirstPTS  int64 // 首包 PTS（NOPTS 记为 NoptsValue）
	LastPTS   int64 // 末包 PTS
	TBNum     int   // 包时间基分子（AVPacket.time_base）
	TBDen     int   // 包时间基分母
}

// ProbeReport 一次探针读取的汇总结果。
type ProbeReport struct {
	Version  uint                  // avformat_version 编码值
	VideoIdx int                   // 视频流下标；-1 表示未找到
	AudioIdx int                   // 音频流下标；-1 表示未找到 / 无音频轨
	Packets  int                   // 累计读到的包数
	Streams  map[int]*StreamStat // 按 stream_index 汇总
}

// Probe 打开 url 读取至多 maxPackets 个包（<=0 表示读到 EOF），汇总流表与包统计。
// keyHex 为 CENC 默认解密 key（hex，16 字节）；空表示输入不加密。
//
// demux-only：只经 libavformat 解封装/读包，不做 remux、不产出 fMP4，用于阶段 1
// 验证公共绑定在 vffmse 路线上读数正确，并摸清关键帧间隔与时间基，供阶段 2 切段参考。
func Probe(dllDir, url, keyHex string, maxPackets int) (*ProbeReport, error) {
	b, err := binding.Load(dllDir)
	if err != nil {
		return nil, err
	}
	if !b.Available() {
		return nil, binding.ErrUnsupported
	}

	dem, err := binding.OpenDemuxer(dllDir, url, binding.OpenConfig{KeyHex: keyHex})
	if err != nil {
		return nil, err
	}
	defer dem.Close()

	rep := &ProbeReport{
		Version:  b.Version(),
		VideoIdx: -1,
		AudioIdx: -1,
		Streams:  map[int]*StreamStat{},
	}
	// 视频轨缺失属于致命情况（vffmse 必须有视频）；音频缺失记 -1，不中断探针。
	if vIdx, err := dem.VideoStreamIndex(); err == nil {
		rep.VideoIdx = vIdx
	} else {
		return nil, err
	}
	if aIdx, err := dem.AudioStreamIndex(); err == nil {
		rep.AudioIdx = aIdx
	}

	if maxPackets <= 0 {
		maxPackets = 1 << 30
	}

	for {
		pkt, err := dem.ReadPacket()
		if err == io.EOF {
			break
		}
		if err != nil {
			return rep, err
		}

		rep.Packets++
		st := rep.Streams[pkt.StreamIndex]
		if st == nil {
			st = &StreamStat{FirstPTS: binding.NoptsValue}
			rep.Streams[pkt.StreamIndex] = st
		}
		st.Packets++
		st.Bytes += int64(pkt.Size)
		if pkt.KeyFrame {
			st.KeyFrames++
		}
		if pkt.PTS != binding.NoptsValue {
			if st.FirstPTS == binding.NoptsValue {
				st.FirstPTS = pkt.PTS
			}
			st.LastPTS = pkt.PTS
		}
		if st.TBDen == 0 {
			st.TBNum, st.TBDen = pkt.TBNum, pkt.TBDen
		}
		if rep.Packets >= maxPackets {
			break
		}
	}
	return rep, nil
}

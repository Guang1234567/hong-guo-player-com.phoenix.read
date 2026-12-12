package vff

import (
	"io"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// StreamStat 单条轨的读包统计（阶段 0 spike 用，验证绑定与布局读数正确）。
type StreamStat struct {
	Packets   int
	Bytes     int64
	KeyFrames int
	LastPTS   int64
}

// ProbeReport 一次探针读取的汇总结果。
type ProbeReport struct {
	Version uint                  // avformat_version 编码值
	Packets int                   // 累计读到的包数
	Streams map[int]*StreamStat // 按 stream_index 汇总
}

// Probe 打开 path 读取至多 maxPackets 个包（<=0 表示读到 EOF），汇总统计。
// 用于阶段 0 验证 dll 绑定、符号解析与 AVPacket 字段偏移是否正确。
func Probe(dllDir, path string, maxPackets int) (*ProbeReport, error) {
	b, err := binding.Load(dllDir)
	if err != nil {
		return nil, err
	}
	if !b.Available() {
		return nil, binding.ErrUnsupported
	}

	dem, err := binding.OpenDemuxer(dllDir, path, binding.OpenConfig{})
	if err != nil {
		return nil, err
	}
	defer dem.Close()

	rep := &ProbeReport{Version: b.Version(), Streams: map[int]*StreamStat{}}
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
			st = &StreamStat{}
			rep.Streams[pkt.StreamIndex] = st
		}
		st.Packets++
		st.Bytes += int64(pkt.Size)
		if pkt.KeyFrame {
			st.KeyFrames++
		}
		if pkt.PTS != binding.NoptsValue {
			st.LastPTS = pkt.PTS
		}
		if rep.Packets >= maxPackets {
			break
		}
	}
	return rep, nil
}

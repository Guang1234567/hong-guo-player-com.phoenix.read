package vff

import (
	"unsafe"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// Remux 把 dem 输入顺序重封装进 muxer：循环 read_frame，按轨号映射后喂给
// muxer；到 EOF 正常结束。不解码像素，包从输入 demuxer 直连输出 muxer，
// 与官方 remux.c 同构。
//
// 生命周期：映射轨的包由 interleaved_write_frame 接管并复位；被丢弃轨
// （字幕等）在此 unref 后跳过。返回后调用方负责 muxer.Close 写尾部分片。
func Remux(dem *binding.Demuxer, mux *Muxer) error {
	// 锚点只取视频轨关键帧：seek 落点按视频关键帧对齐，音频包不进对照表。
	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		return err
	}

	for {
		ret := dem.Lib().ReadFrame(dem.Ctx(), dem.Pkt())
		if ret < 0 {
			if int32(ret) == binding.ErrorEOF {
				return nil
			}
			return binding.NewFatalError("av_read_frame", int32(ret))
		}

		p := (*binding.AvPacket)(unsafe.Pointer(dem.Pkt()))
		inIdx := int(p.StreamIndex)

		// 方案 B 记账：视频关键帧且源位置已知时，记一条 输出水位 ↔ 关键帧定位 锚点。
		// 必须在 WriteRawPacket 之前读取——库接管包内容并复位后 pos/flags 会被清掉。
		// outPos 取喂入时刻的已刷出水位，分片刷出可能略滞后，查表靠 BACKWARD 回退吸收。
		if mux.anchors != nil && inIdx == vIdx &&
			(p.Flags&binding.PktFlagKey) != 0 && p.Pos >= 0 {
			mux.anchors.record(anchor{
				outOffset: mux.outPos,
				srcPos:    p.Pos,
				ptsUs:     packetPtsUs(p),
				streamIdx: inIdx,
			})
		}

		if err := mux.WriteRawPacket(dem.Pkt(), inIdx); err != nil {
			dem.Lib().PacketUnref(dem.Pkt())
			return err
		}

		// 丢弃轨未被 muxer 接管，需手动 unref；映射轨已被库复位。
		if inIdx < 0 || inIdx >= len(mux.mapping) || mux.mapping[inIdx] < 0 {
			dem.Lib().PacketUnref(dem.Pkt())
		}
	}
}

// RemuxAndClose 跑完 Remux 后关闭 muxer（写 trailer 并释放上下文）。
// 适合一次性把整集 remux 到 writer 的场景。
func RemuxAndClose(dem *binding.Demuxer, mux *Muxer) error {
	err := Remux(dem, mux)
	mux.Close()
	return err
}

// packetPtsUs 把包的 pts 按其 time_base 换算成 AV_TIME_BASE（微秒）；时间戳缺失或
// 时间基非法时返回 -1，调用方据此跳过时间定位。
func packetPtsUs(p *binding.AvPacket) int64 {
	if p.PTS == binding.NoptsValue || p.PTS < 0 || p.TBDen <= 0 {
		return -1
	}
	num := int64(p.TBNum)
	if num <= 0 {
		num = 1
	}
	return p.PTS * num * binding.TimeBase / int64(p.TBDen)
}

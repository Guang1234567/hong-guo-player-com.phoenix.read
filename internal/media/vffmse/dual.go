package vffmse

import (
	"strconv"
	"unsafe"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// DualMuxer 是双 sb 路线的后端装配：视频、音频各持一个单轨 TrackFragmentMuxer，同一
// demuxer 读出的包按轨分流到对应封装器。与旧混装单 muxer 通路（feedPlaySegment）并存。
//
// 各轨独立归一化到片内从 0 起，首包全局 DTS 解码秒记为起点水位，供双 sb 各自
// timestampOffset 对齐使用；音频轨可选，无音频容器时 audio 为 nil。
type DualMuxer struct {
	video *TrackFragmentMuxer
	audio *TrackFragmentMuxer
	vIdx  int
	aIdx  int

	videoStartDtsSec float64
	audioStartDtsSec float64
	videoPackets     int
	audioPackets     int
}

// NewDualMuxer 基于已打开的 Demuxer 建双轨封装器：视频轨必建，音频轨缺失/不可复制时
// audio 置 nil（HasAudio()=false），不视为致命错误。
func NewDualMuxer(dem *binding.Demuxer) (*DualMuxer, error) {
	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		return nil, err
	}
	vMux, err := NewTrackFragmentMuxer(dem, binding.MediaTypeVideo)
	if err != nil {
		return nil, err
	}
	d := &DualMuxer{
		video:            vMux,
		vIdx:             vIdx,
		videoStartDtsSec: -1,
		audioStartDtsSec: -1,
	}

	if aIdx, aErr := dem.AudioStreamIndex(); aErr == nil {
		aMux, err := NewTrackFragmentMuxer(dem, binding.MediaTypeAudio)
		if err != nil {
			vMux.Close()
			return nil, err
		}
		d.audio = aMux
		d.aIdx = aIdx
	} else {
		d.aIdx = -1
	}
	return d, nil
}

// feed 把一包分流到对应单轨 muxer。返回 true 表示已被某条轨接管（库内 packet 已被
// write_frame 复位）；返回 false 表示未接管（字幕等丢弃轨），由调用方负责 unref。
// 起点 DTS 必须在 WriteRawPacket 之前读取——封装器归一化会改写包内时间戳。
func (d *DualMuxer) Feed(dem *binding.Demuxer, pkt uintptr) (bool, error) {
	p := (*binding.AvPacket)(unsafe.Pointer(pkt))
	inIdx := int(p.StreamIndex)
	switch inIdx {
	case d.vIdx:
		if d.videoPackets == 0 {
			tbNum, tbDen := streamTimeBase(dem, d.vIdx)
			dtsSec := dtsToSec(p.DTS, tbNum, tbDen)
			// 与旧单 sb 通路同口径：片内归一化基准取 DTS（tfdt/前端 offset 解码轴同轴）；
			// 首包 DTS 为负（前导偏移 / 负 ctts / edit list）时负 offset 不常规，回退 PTS 起点秒兜底。
			if dtsSec >= 0 {
				d.videoStartDtsSec = dtsSec
			} else {
				d.videoStartDtsSec = ptsToSec(p.PTS, tbNum, tbDen)
			}
		}
		if err := d.video.WriteRawPacket(pkt, inIdx); err != nil {
			return false, err
		}
		d.videoPackets++
		return true, nil
	case d.aIdx:
		if d.audio != nil {
			if d.audioPackets == 0 {
				aNum, aDen := streamTimeBase(dem, d.aIdx)
				aDtsSec := dtsToSec(p.DTS, aNum, aDen)
				aPtsSec := ptsToSec(p.PTS, aNum, aDen)
				switch {
				case aDtsSec >= 0:
					d.audioStartDtsSec = aDtsSec
				case aPtsSec >= 0:
					d.audioStartDtsSec = aPtsSec
				case d.videoStartDtsSec >= 0:
					// 补强：两轨对齐同一关键帧起片，音频前导偏移在片内归一化时已消掉；首包
					// DTS/PTS 都给不出非负起点时，全局解码位置回退视频起点秒，避免前端 offset
					// 沿用上一轮末片位置导致首片音频错放、0~首段空窗。
					d.audioStartDtsSec = d.videoStartDtsSec
				default:
					d.audioStartDtsSec = -1
				}
			}
			if err := d.audio.WriteRawPacket(pkt, inIdx); err != nil {
				return false, err
			}
			d.audioPackets++
			return true, nil
		}
	}
	return false, nil
}

func (d *DualMuxer) HasAudio() bool { return d.audio != nil }

func (d *DualMuxer) VideoInit() []byte { return d.video.InitBytes() }
func (d *DualMuxer) AudioInit() []byte {
	if d.audio == nil {
		return nil
	}
	return d.audio.InitBytes()
}
func (d *DualMuxer) VideoFrag() []byte { return d.video.FragBytes() }
func (d *DualMuxer) AudioFrag() []byte {
	if d.audio == nil {
		return nil
	}
	return d.audio.FragBytes()
}

// VideoGlobalFrag / AudioGlobalFrag 全局连续轴口径分片：tfdt 基准回写到整集绝对位置。
func (d *DualMuxer) VideoGlobalFrag() []byte { return d.video.GlobalFragBytes() }
func (d *DualMuxer) AudioGlobalFrag() []byte {
	if d.audio == nil {
		return nil
	}
	return d.audio.GlobalFragBytes()
}

// Close 关闭两条轨封装器；可重复调用由底层 muxer 兜底。
func (d *DualMuxer) Close() {
	d.video.Close()
	if d.audio != nil {
		d.audio.Close()
	}
}

// DualSegment 是双轨一片的回传统计：两轨起点解码轴 DTS 秒（各自 timestampOffset 对齐用），
// 以及跳出本片的下一视频关键帧呈现锚点（PTS 秒 + 原始刻度整数）。
type DualSegment struct {
	VideoStartDtsSec float64
	AudioStartDtsSec float64
	NextKeyPtsSec    float64
	NextKeyPtsTick   int64
}

// FeedDualSegment 从当前 seek 位置喂到本片边界，包分流进双单轨 muxer。收片规则与
// FeedPlaySegment 一致：起点必须落视频关键帧；已出视频包后再遇视频关键帧即收片，该帧
// 不写本片、留给下一片；时长/字节封顶仅顺延到下一关键帧，不在非关键帧硬切。
//
// 与旧单 muxer 通路的区别：**不按视频水位超前裁音频**——音频包完整跟随本片，A/V 对齐
// 交解码器按 PTS 时钟完成（mpv 式同步）；这里只保留末帧水位诊断日志。
func FeedDualSegment(
	dem *binding.Demuxer,
	d *DualMuxer,
	vIdx int,
	seekPts float64,
	logf func(format string, args ...any),
) (DualSegment, error) {
	lib := dem.Lib()
	fedVideo := false
	tbNum, tbDen := streamTimeBase(dem, vIdx)
	aNum, aDen := 1, 1
	if d.HasAudio() {
		aNum, aDen = streamTimeBase(dem, d.aIdx)
	}

	lastVideoPtsSec := -1.0
	lastAudioPtsSec := -1.0
	durStartSec := -1.0
	totalBytes := 0
	capLogged := false

	for {
		ret := lib.ReadFrame(dem.Ctx(), dem.Pkt())
		if ret < 0 {
			if int32(ret) == binding.ErrorEOF {
				if logf != nil {
					gap := lastAudioPtsSec - lastVideoPtsSec
					logf("dual tail video=%.2f audio=%.2f gap(a-v)=%.2f", lastVideoPtsSec, lastAudioPtsSec, gap)
				}
				return DualSegment{
					VideoStartDtsSec: d.videoStartDtsSec,
					AudioStartDtsSec: d.audioStartDtsSec,
					NextKeyPtsSec:   -1,
					NextKeyPtsTick:  -1,
				}, nil
			}
			return DualSegment{}, binding.NewFatalError("av_read_frame", int32(ret))
		}

		p := (*binding.AvPacket)(unsafe.Pointer(dem.Pkt()))
		inIdx := int(p.StreamIndex)

		// 起点校正：未封装视频包前，非视频包与非关键帧一律丢弃，保证分片以关键帧起片。
		if !fedVideo {
			if inIdx != vIdx {
				lib.PacketUnref(dem.Pkt())
				continue
			}
			if (p.Flags & binding.PktFlagKey) == 0 {
				lib.PacketUnref(dem.Pkt())
				continue
			}
		}

		// 边界关键帧：本片已出视频包后再遇关键帧，当前 GOP 收完；该帧留给下一片，不写入。
		if inIdx == vIdx && (p.Flags&binding.PktFlagKey) != 0 && fedVideo {
			nextSec := ptsToSec(p.PTS, tbNum, tbDen)
			nextTick := p.PTS
			if logf != nil {
				nextDtsSec := dtsToSec(p.DTS, tbNum, tbDen)
				nalTyp, nalName, nalOk := hevcNALType(packetPayload(p))
				nalDesc := "?"
				if nalOk {
					nalDesc = strconv.Itoa(nalTyp) + "(" + nalName + ")"
				}
				logf("dual boundary keyframe pts=%d dts=%d ptsSec=%.2f dtsSec=%.2f nal=%s cut-here",
					p.PTS, p.DTS, nextSec, nextDtsSec, nalDesc)
			}
			lib.PacketUnref(dem.Pkt())
			return DualSegment{
				VideoStartDtsSec: d.videoStartDtsSec,
				AudioStartDtsSec: d.audioStartDtsSec,
				NextKeyPtsSec:    nextSec,
				NextKeyPtsTick:   nextTick,
			}, nil
		}

		if logf != nil && inIdx == vIdx && !fedVideo {
			dtsSec := dtsToSec(p.DTS, tbNum, tbDen)
			ptsSec := ptsToSec(p.PTS, tbNum, tbDen)
			logf("dual firstVideo dts=%d pts=%d dtsSec=%.2f ptsSec=%.2f ctsOff=%.2f",
				p.DTS, p.PTS, dtsSec, ptsSec, ptsSec-dtsSec)
		}

		// 时间戳必须在 WriteRawPacket 之前取：interleaved_write_frame 复位库内 packet 并
		// 平移时间轴，写包后再读 PTS/DTS 得到 NOPTS/平移值，末帧水位会恒为 -1。
		var vPtsSec, vDtsSec, aSec float64
		vPtsSec, vDtsSec, aSec = -1, -1, -1
		if inIdx == vIdx {
			vPtsSec = ptsToSec(p.PTS, tbNum, tbDen)
			vDtsSec = dtsToSec(p.DTS, tbNum, tbDen)
		} else if d.HasAudio() && inIdx == d.aIdx {
			aSec = ptsToSec(p.PTS, aNum, aDen)
		}

		took, err := d.Feed(dem, dem.Pkt())
		if err != nil {
			return DualSegment{}, err
		}
		if !took {
			lib.PacketUnref(dem.Pkt())
			continue
		}

		if inIdx == vIdx {
			fedVideo = true
			if vPtsSec >= 0 {
				lastVideoPtsSec = vPtsSec
			}
			if vDtsSec >= 0 {
				if durStartSec < 0 {
					durStartSec = vDtsSec
				}
				if durStartSec >= 0 && vDtsSec-durStartSec > maxPlaySegSec && !capLogged {
					capLogged = true
					if logf != nil {
						logf("dual hit duration cap %.2fs, wait next keyframe", vDtsSec-durStartSec)
					}
				}
			}
		} else if d.HasAudio() && inIdx == d.aIdx {
			if aSec >= 0 {
				lastAudioPtsSec = aSec
			}
		}
		totalBytes += int(p.Size)
		if totalBytes > maxPlaySegBytes && !capLogged {
			capLogged = true
			if logf != nil {
				logf("dual hit bytes cap %d, wait next keyframe", totalBytes)
			}
		}
	}
}

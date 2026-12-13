package vffmse

import (
	"context"
	"net/http"
	"strconv"
	"unsafe"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// 单片边界参数（参照 mpv 水位思路缩到单片粒度）：
//   - 起点对齐视频关键帧（对齐 mpv seek 落点到关键帧的语义）；
//   - 时长 / 字节封顶仅作超长 GOP 兜底：达到上限后顺延到下一个关键帧再收片，不在
//     非关键帧处硬切（硬切出的片缺前向参考帧，浏览器无法独立解码）。
const (
	// 单片时长 / 字节上限：达到任一上限后顺延到下一个关键帧再收片，不在非关键帧处硬切。
	// 实测本线 1080p HEVC 码率约 2.0~2.5Mbps（峰值短片段 ~2.5Mbps）；16MB 字节兜底
	// 按 3Mbps 可兜 ~42s、按 5Mbps ~25s，远大于 10s 目标，仅防异常超大单片撑爆内存。
	maxPlaySegSec   = 10.0
	maxPlaySegBytes = 16 * 1024 * 1024
	// startLag 是 seek 落点允许回退到目标之前的最大前导（秒）：BACKWARD seek 本就允许
	// 落到目标前一个关键帧；若落点关键帧比这更早（越过至少一个 GOP，多为索引/边界
	// 舍入导致回退过度），则顺读丢弃到目标附近关键帧再封装，对齐 mpv seek 后顺读队列
	// 的校正行为，避免在旧 GOP 原地打转。
	startLag = 3.0
	// audioGraceSec 是音频相对视频水位允许超前的容差（秒）：交错容器里音频包常略领先
	// 视频包，给一个音频帧量级的余量避免误裁；超过该水位的音频包不写入本片，留给下一片
	// 按秒 seek 重新定位，消除跨片音频重叠。
	audioGraceSec = 0.05
)

// ServePlay 按需播放入口：续片链统一走解码轴 DTS。入参 seekDts 为目标关键帧的 DTS 秒，
// 在新会话内现场 seek，从落点关键帧顺序读出一片 fMP4（moof+mdat）回吐。方案甲：每请求
// 新建 Demuxer，结束即关闭，不跨请求复用会话。
//
// 排查口径（#148）：摘掉 BACKWARD 方向标志与失败重试容错，flags=0 让库按默认方向落点；
// 整条续片链（请求锚点、起点回传、去重、下一关键帧）只走 DTS 解码轴，不引入 PTS 第二轴，
// 静态样本表仅作落点核对日志，不参与 seek 入参。
//
// 响应头 X-Next-Key-Sec 回传本片之后的下一个视频关键帧 **DTS 解码轴秒**（无则不写）。
func (m *Manager) ServePlay(w http.ResponseWriter, r *http.Request, src Source, seekDts float64) {
	dem, err := binding.OpenDemuxer(m.dllDir, src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.backend.Logf("vffmse play open episode=%s dts=%.2f: %v", src.EpisodeID, seekDts, err)
		http.Error(w, "vffmse play unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		m.backend.Logf("vffmse play video stream episode=%s dts=%.2f: %v", src.EpisodeID, seekDts, err)
		http.Error(w, "vffmse play unavailable", http.StatusBadGateway)
		return
	}

	// 音频轨可选：无独立音频轨/容器无音频时记 -1，喂包循环按纯视频处理。
	aIdx := -1
	if ai, err := dem.AudioStreamIndex(); err == nil {
		aIdx = ai
	}

	// 静态样本表仅用于落点核对 / 探针日志，不决定喂库的 seek 入参。
	tableHit, tableNext, haveTable := m.lookupTable(r.Context(), src, seekDts)

	tbNum, tbDen := streamTimeBase(dem, vIdx)
	// 全链路 DTS：入参 seekDts 即解码轴秒，按视频流 timebase 刻度喂指定流；负值 clamp 到 0。
	seekSec := seekDts
	if seekSec < 0 {
		seekSec = 0
	}
	seekTs := int64(seekSec * float64(tbDen) / float64(tbNum))
	// flags=0：不挂 BACKWARD、不做失败去标志重试，先观察库在单一 DTS 轴上的原始落点。
	if err := dem.Seek(vIdx, seekTs, 0); err != nil {
		m.backend.Logf("vffmse play seek episode=%s dts=%.2f ts=%d tb=%d/%d: %v",
			src.EpisodeID, seekDts, seekTs, tbNum, tbDen, err)
		http.Error(w, "vffmse play seek failed", http.StatusBadGateway)
		return
	}
	dem.Flush()

	if haveTable {
		// 静态表仅作落点核对：不决定喂库 seek 入参。取证容器 stss 存在性与同步样本占比，
		// 区分「stss 同步」与「缺 stss 默认全 true」；不再每请求打全量 sync 列表。
		nextDts := -1.0
		nextSync := false
		if tableNext != nil {
			nextDts = tableNext.dtsSec
			nextSync = tableNext.isSync
		}
		stssPresent, syncCount, total := false, 0, 0
		if pt, err := m.parsedTable(r.Context(), src); err == nil && pt != nil && pt.VideoTrack != nil {
			st := pt.VideoTrack
			stssPresent = st.StssPresent
			total = len(st.Samples)
			for _, s := range st.Samples {
				if s.IsSync {
					syncCount++
				}
			}
		}
		m.backend.Logf("vffmse table episode=%s seek=%.2f hitDts=%.2f hitPts=%.2f cts=%d nextDts=%.2f nextSync=%v stss=%v sync=%d/%d",
			src.EpisodeID, seekDts, tableHit.dtsSec, tableHit.ptsSec, tableHit.ctsOffset, nextDts, nextSync, stssPresent, syncCount, total)
	}

	mx, err := NewFragmentMuxer(dem)
	if err != nil {
		m.backend.Logf("vffmse play muxer episode=%s dts=%.2f: %v", src.EpisodeID, seekDts, err)
		http.Error(w, "vffmse play unavailable", http.StatusBadGateway)
		return
	}
	defer mx.Close()

	segStartDtsSec, nextKeySec, err := feedPlaySegment(dem, mx, vIdx, aIdx, seekDts, func(format string, args ...any) {
		m.backend.Logf("vffmse play episode=%s dts=%.2f "+format,
			append([]any{src.EpisodeID, seekDts}, args...)...)
	})
	if err != nil {
		m.backend.Logf("vffmse play feed episode=%s dts=%.2f: %v", src.EpisodeID, seekDts, err)
		http.Error(w, "vffmse play unavailable", http.StatusBadGateway)
		return
	}

	mx.Close() // 先关闭刷出库内缓冲，再剥离 moof/mdat。
	data := mx.FragBytes()
	if len(data) == 0 {
		m.backend.Logf("vffmse play empty episode=%s dts=%.2f", src.EpisodeID, seekDts)
		http.Error(w, "vffmse play empty", http.StatusBadGateway)
		return
	}
	// 全 DTS 轴回传：X-Seg-Start-Dts-Sec 本片起点解码轴秒（timestampOffset 对齐 + 去重判定）；
	// X-Next-Key-Sec 下一边界关键帧解码轴秒（下一片 seek_dts 锚点）。
	if segStartDtsSec >= 0 {
		w.Header().Set("X-Seg-Start-Dts-Sec", strconv.FormatFloat(segStartDtsSec, 'f', 3, 64))
	}
	if nextKeySec >= 0 {
		w.Header().Set("X-Next-Key-Sec", strconv.FormatFloat(nextKeySec, 'f', 3, 64))
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
	m.backend.Logf("vffmse play episode=%s dts=%.2f bytes=%d startDts=%.2f nextKey=%.2f",
		src.EpisodeID, seekDts, len(data), segStartDtsSec, nextKeySec)
}

// feedPlaySegment 从当前 seek 位置喂到本片边界：已喂视频包后再遇视频关键帧即收片；
// 累计时长/字节达到上限后顺延到下一个关键帧收片。音频包随视频片一起喂入；被丢弃
// 轨由调用侧 unref。logf 为诊断日志回调（可为 nil）。seekDts 为本次请求的解码轴目标秒
// （仅日志与落点参考）。
//
// 返回 segStartDtsSec：本片首个视频包的 **DTS 解码轴秒**（offset 对齐 + 去重判定，全链路
// 单一解码轴）；nextKeySec：收片时跳出本片的那个视频关键帧 **DTS 解码轴秒**（下一片
// seek_dts 锚点）；读到 EOF 或无下一关键帧时 nextKeySec 返回 -1。
func feedPlaySegment(
	dem *binding.Demuxer,
	mx *FragmentMuxer,
	vIdx int,
	aIdx int,
	seekDts float64,
	logf func(format string, args ...any),
) (segStartDtsSec, nextKeySec float64, err error) {
	lib := dem.Lib()
	fedVideo := false
	tbNum, tbDen := streamTimeBase(dem, vIdx)
	aNum, aDen := 1, 1
	if aIdx >= 0 {
		aNum, aDen = streamTimeBase(dem, aIdx)
	}
	segStartDtsSec = -1.0
	durStartSec := -1.0
	// videoEndSec 是本片已写入视频包的最大呈现秒（PTS 轴），作为音频裁剪水位；
	// 未写入任何视频包前为 -1，超前音频先放行对齐起点。
	videoEndSec := -1.0
	// 末帧水位（诊断 #132）：本片实际写入两轨的最后呈现秒，EOF 退出前打出，
	// 核对末片音视频收尾差与方向，不参与裁剪决策。
	lastVideoPtsSec := -1.0
	lastAudioPtsSec := -1.0
	totalBytes := 0
	capLogged := false

	for {
		ret := lib.ReadFrame(dem.Ctx(), dem.Pkt())
		if ret < 0 {
			if int32(ret) == binding.ErrorEOF {
				if logf != nil {
					gap := lastAudioPtsSec - lastVideoPtsSec
					logf("tail video=%.2f audio=%.2f gap(a-v)=%.2f", lastVideoPtsSec, lastAudioPtsSec, gap)
				}
				return segStartDtsSec, -1, nil
			}
			return segStartDtsSec, -1, binding.NewFatalError("av_read_frame", int32(ret))
		}

		p := (*binding.AvPacket)(unsafe.Pointer(dem.Pkt()))
		inIdx := int(p.StreamIndex)

		// 起点落点校正：未封装任何视频包前，起点必须是关键帧（MSE 分片须能独立解码，
		// 不能以 P 帧开头）。非关键帧与起点前音频一律丢弃；若落点关键帧仍明显早于目标
		// （越过一个 GOP，回退过度），继续顺读到目标附近关键帧再封装，对齐 mpv seek 后
		// 顺读队列的校正行为，避免在旧 GOP 原地打转。
		if !fedVideo {
			if inIdx != vIdx {
				lib.PacketUnref(dem.Pkt())
				continue
			}
			if (p.Flags & binding.PktFlagKey) == 0 {
				lib.PacketUnref(dem.Pkt())
				continue
			}
			// 排查期（#146）：去掉 startLag「落点过早则顺读丢到目标附近」的校正容错，
			// 库落在哪帧就从哪帧起片，保留库原始落点观察。
		}

		// 边界关键帧：本片已出视频包后再遇关键帧，说明当前 GOP 已收完。方案 A 实验口径：
		// 不把该边界帧写进本片尾部，本片停在上一 GOP 末帧；该帧留给下一片按 nextSec
		// seek 起片。全 DTS 口径：nextSec 取该帧 **DTS 解码轴秒**，前端把它作为下一片
		// seek_dts 发回后端，续片链与起点回传、去重判定都走解码轴，不引入 PTS 第二轴。
		if inIdx == vIdx && (p.Flags&binding.PktFlagKey) != 0 && fedVideo {
			nextSec := dtsToSec(p.DTS, tbNum, tbDen)
			// 诊断：解析边界包首个 NAL 单元的真实类型，核对容器 key 标记与编码接入点
			// （IDR 19/20 vs CRA 21 vs TRAIL 0/1）是否一致；仅读负载，不留存拷贝。
			nalTyp, nalName, nalOk := hevcNALType(packetPayload(p))
			nalDesc := "?"
			if nalOk {
				nalDesc = strconv.Itoa(nalTyp) + "(" + nalName + ")"
			}
			if logf != nil {
				logf("boundary keyframe pts=%d dts=%d ptsSec=%.2f dtsSec=%.2f nal=%s cut-here",
					p.PTS, p.DTS, ptsToSec(p.PTS, tbNum, tbDen), nextSec, nalDesc)
			}
			lib.PacketUnref(dem.Pkt())
			return segStartDtsSec, nextSec, nil
		}

		if logf != nil && inIdx == vIdx && !fedVideo {
			dtsSec := dtsToSec(p.DTS, tbNum, tbDen)
			ptsSec := ptsToSec(p.PTS, tbNum, tbDen)
			nalTyp, nalName, nalOk := hevcNALType(packetPayload(p))
			nalDesc := "?"
			if nalOk {
				nalDesc = strconv.Itoa(nalTyp) + "(" + nalName + ")"
			}
			logf("firstVideo dts=%d pts=%d dtsSec=%.2f ptsSec=%.2f ctsOff=%.2f key=%v nal=%s",
				p.DTS, p.PTS, dtsSec, ptsSec, ptsSec-dtsSec, (p.Flags&binding.PktFlagKey) != 0, nalDesc)
		}

		// 音频按视频水位同步截止：交错容器里音频包常超前视频，超过本片视频呈现水位
		// （含一帧容差）的音频包不写入本片，unref 留待下一片按秒 seek 重新定位，避免
		// 跨片音频在 MSE 缓冲里重叠、拖死 A/V 同步。
		var aSec float64 = -1.0
		if inIdx == aIdx {
			aSec = ptsToSec(p.PTS, aNum, aDen)
			if videoEndSec >= 0 && aSec >= 0 && aSec > videoEndSec+audioGraceSec {
				lib.PacketUnref(dem.Pkt())
				continue
			}
		}

		// 起点秒 / DTS / 包长都必须在 WriteRawPacket 之前取：interleaved_write_frame 接管
		// 并复位库内 packet，之后 PTS/DTS/Size 会变成 NOPTS/0，再换算只会得到 -1。
		var dtsSec float64
		var vPtsSec float64 = -1.0
		var pktSize int
		if inIdx == vIdx {
			dtsSec = dtsToSec(p.DTS, tbNum, tbDen)
			ptsSecHead := ptsToSec(p.PTS, tbNum, tbDen)
			vPtsSec = ptsSecHead
			if !fedVideo {
				// DTS 解码轴起点：片内归一化基准取 DTS，tfdt/前端 offset 也认解码轴，二者
				// 同轴才不会被 ctsOffset（B 帧重排）摆偏。首包 DTS 为负（前导偏移）时负
				// offset 不常规，回退 PTS 起点秒兜底。
				if dtsSec >= 0 {
					segStartDtsSec = dtsSec
				} else {
					segStartDtsSec = ptsSecHead
				}
			}
		}
		pktSize = int(p.Size)

		if err := mx.WriteRawPacket(dem.Pkt(), inIdx); err != nil {
			lib.PacketUnref(dem.Pkt())
			return segStartDtsSec, -1, err
		}
		if inIdx == vIdx {
			fedVideo = true
			// 水位一律用写包前取出的 vPtsSec：WriteRawPacket 会复位库内 packet 的
			// PTS/DTS，写包后再读 p.PTS 得到 NOPTS，水位会恒为 -1、音频裁剪失效。
			if vPtsSec >= 0 && vPtsSec > videoEndSec {
				videoEndSec = vPtsSec
			}
			if vPtsSec >= 0 {
				lastVideoPtsSec = vPtsSec
			}
			sec := dtsSec
			if durStartSec < 0 && sec >= 0 {
				durStartSec = sec
			}
			if sec >= 0 && durStartSec >= 0 && sec-durStartSec > maxPlaySegSec {
				if !capLogged && logf != nil {
					capLogged = true
					logf("hit duration cap %.2fs, wait next keyframe", sec-durStartSec)
				}
			}
		}
		if inIdx == aIdx && aSec >= 0 {
			lastAudioPtsSec = aSec
		}
		totalBytes += pktSize
		if totalBytes > maxPlaySegBytes {
			if !capLogged && logf != nil {
				capLogged = true
				logf("hit bytes cap %d, wait next keyframe", totalBytes)
			}
		}

		// 丢弃轨未被封装器接管，需手动 unref；映射轨已被库复位。
		if inIdx < 0 || inIdx >= len(mx.mapping) || mx.mapping[inIdx] < 0 {
			lib.PacketUnref(dem.Pkt())
		}
	}
}

// lookupTable 取静态样本表并在目标秒附近定位关键帧，仅作落点核对 / 探针日志，不决定
// 喂库 seek 入参；无表 / 不可定位返回 ok=false。
func (m *Manager) lookupTable(ctx context.Context, src Source, targetSec float64) (hit frameAnchor, next *frameAnchor, ok bool) {
	parsed, err := m.parsedTable(ctx, src)
	if err != nil || parsed == nil {
		return hit, nil, false
	}
	h, n, good := locateKeyFrame(parsed, targetSec)
	return h, n, good
}

// streamTimeBase 取输入第 idx 条流的时间基（num/den）；流缺失返回 1/1 兜底。
func streamTimeBase(dem *binding.Demuxer, idx int) (int, int) {
	if idx < 0 {
		return 1, 1
	}
	ctx := (*binding.AvFormatContext)(unsafe.Pointer(dem.Ctx()))
	st := inputStreamAt(ctx, uint32(idx))
	if st == nil {
		return 1, 1
	}
	return normTB(st.TBNum, st.TBDen)
}

// ptsToSec 把包 PTS 按给定流时间基换算成秒；NOPTS/非法返回 -1。
func ptsToSec(pts int64, tbNum, tbDen int) float64 {
	if pts == binding.NoptsValue || pts < 0 || tbDen <= 0 {
		return -1
	}
	num := tbNum
	if num <= 0 {
		num = 1
	}
	return float64(pts*int64(num)) / float64(tbDen)
}

// dtsToSec 解码轴换算：仅 NOPTS/非法时间基返回 -1；DTS 为负（起始前导偏移 / B 帧前向
// 参考）保留真实负值，不像 PTS 那样把 <0 当非法。
func dtsToSec(pts int64, tbNum, tbDen int) float64 {
	if pts == binding.NoptsValue || tbDen <= 0 {
		return -1
	}
	num := tbNum
	if num <= 0 {
		num = 1
	}
	return float64(pts*int64(num)) / float64(tbDen)
}

// packetPayload 取库内 packet 负载切片；仅在 Unref 前当次读取有效，不得留存。
func packetPayload(p *binding.AvPacket) []byte {
	if p.Data == nil || p.Size <= 0 {
		return nil
	}
	return unsafe.Slice((*byte)(p.Data), int(p.Size))
}

// hevcNALType 解析负载首个 NAL 单元的类型号与名称；兼容 length-prefixed（hvc1/
// bytevc1，4 字节大端长度前缀）与 annex B 起始码（3/4 字节 00 00 01 / 00 00 00 01）。
// 无法判定时 ok=false。
func hevcNALType(data []byte) (typ int, name string, ok bool) {
	if len(data) < 4 {
		return 0, "", false
	}
	var h []byte
	switch {
	case data[0] == 0 && data[1] == 0 && data[2] == 1:
		h = data[3:] // 3 字节起始码
	case data[0] == 0 && data[1] == 0 && data[2] == 0 && data[3] == 1:
		h = data[4:] // 4 字节起始码
	default:
		h = data[4:] // length-prefixed：跳过 4 字节 NAL 长度
	}
	if len(h) < 2 {
		return 0, "", false
	}
	// HEVC NAL header：forbidden_zero_bit(1) + nal_unit_type(6) + nuh_layer_id(1)。
	typ = int((h[0] >> 1) & 0x3f)
	return typ, hevcNALName(typ), true
}

// hevcNALName 把常用 HEVC NAL unit type 映射为可读名；未列类型返回 typeN。
func hevcNALName(typ int) string {
	switch typ {
	case 0:
		return "TRAIL_N"
	case 1:
		return "TRAIL_R"
	case 16:
		return "VPS"
	case 17:
		return "SPS"
	case 18:
		return "BLA"
	case 19:
		return "IDR_W_RADL"
	case 20:
		return "IDR_N_LP"
	case 21:
		return "CRA"
	case 32:
		return "PREFIX_SEI"
	case 39:
		return "SUFFIX_SEI"
	default:
		return "type" + strconv.Itoa(typ)
	}
}

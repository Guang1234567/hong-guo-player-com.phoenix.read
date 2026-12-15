package vffmse

import (
	"net/http"
	"strconv"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// 双 sb 路线（dual）出口，节奏 2 与旧混装单 muxer 出口并存：
//   - 旧：/init、/play 出混装 fMP4，前端单 SourceBuffer（现状通路，保留不动）；
//   - 新：/dual_init、/dual_play 出分轨双块，前端双 SourceBuffer（videoSb/audioSb）以后接线。
//
// 双块 body 布局统一为 [视频块][音频块]；各轨字节长度与起点 DTS 解码秒走响应头，前端
// 按长度切分、分别 append 到对应 sb。音频轨缺失时音频块为空、长度头为 0。
//
// 喂库契约与旧通路一致：呈现轴 PTS + BACKWARD；seek_tick 为边界关键帧原始刻度无损锚点，
// seek_pts 为目标呈现秒。区别仅在封装分轨、不在封装层裁音频（A/V 对齐交解码器时钟）。

// ServeDualInit 双轨 init 段：[videoInit][audioInit]。
func (m *Manager) ServeDualInit(w http.ResponseWriter, r *http.Request, src Source) {
	dem, err := binding.OpenDemuxer(m.dllDir, src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.backend.Logf("vffmse dual init open episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse dual init unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	dual, err := newDualMuxer(dem)
	if err != nil {
		m.backend.Logf("vffmse dual init muxer episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse dual init unavailable", http.StatusBadGateway)
		return
	}
	defer dual.close()

	vInit := dual.videoInit()
	aInit := dual.audioInit()
	if len(vInit) == 0 {
		m.backend.Logf("vffmse dual init empty episode=%s", src.EpisodeID)
		http.Error(w, "vffmse dual init empty", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("X-Video-Bytes", strconv.Itoa(len(vInit)))
	w.Header().Set("X-Audio-Bytes", strconv.Itoa(len(aInit)))
	// 整集时长：静态样本表 mvhd/视频轨标称秒（已缓存，零额外回源）。empty_moov 的
	// init 段 mvhd duration=0，浏览器 MSE 派生不出 duration；回传该秒供前端 MediaSource
	// .duration 赋值。取表失败不阻断 init，留前端按剧集元数据兜底。
	if pt, perr := m.parsedTable(r.Context(), src); perr != nil {
		m.backend.Logf("vffmse dual init duration table episode=%s: %v", src.EpisodeID, perr)
	} else if pt != nil {
		m.backend.Logf("vffmse dual init duration episode=%s sec=%.2f vSamples=%d",
			src.EpisodeID, pt.DurationSec, len(pt.VideoTrack.Samples))
		if pt.DurationSec > 0 {
			w.Header().Set("X-Duration-Sec", strconv.FormatFloat(pt.DurationSec, 'f', 3, 64))
		}
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(vInit)+len(aInit)))
	_, _ = w.Write(vInit)
	if len(aInit) > 0 {
		_, _ = w.Write(aInit)
	}
	m.backend.Logf("vffmse dual init episode=%s video=%d audio=%d", src.EpisodeID, len(vInit), len(aInit))
}

// ServeDualPlay 双轨一片：[videoFrag][audioFrag]，锚点头仅由视频轨产生。
func (m *Manager) ServeDualPlay(w http.ResponseWriter, r *http.Request, src Source, seekPts float64, seekTick int64) {
	dem, err := binding.OpenDemuxer(m.dllDir, src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.backend.Logf("vffmse dual play open episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual play unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		m.backend.Logf("vffmse dual play video stream episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual play unavailable", http.StatusBadGateway)
		return
	}

	tbNum, tbDen := streamTimeBase(dem, vIdx)
	var seekTs int64
	if seekTick >= 0 {
		seekTs = seekTick
	} else {
		seekSec := seekPts
		if seekSec < 0 {
			seekSec = 0
		}
		seekTs = int64(seekSec * float64(tbDen) / float64(tbNum))
	}
	if err := dem.Seek(vIdx, seekTs, binding.SeekBackward); err != nil {
		m.backend.Logf("vffmse dual play seek episode=%s pts=%.2f tick=%d ts=%d: %v",
			src.EpisodeID, seekPts, seekTick, seekTs, err)
		http.Error(w, "vffmse dual play seek failed", http.StatusBadGateway)
		return
	}
	dem.Flush()

	dual, err := newDualMuxer(dem)
	if err != nil {
		m.backend.Logf("vffmse dual play muxer episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual play unavailable", http.StatusBadGateway)
		return
	}

	logf := func(format string, args ...any) {
		m.backend.Logf("vffmse dual episode=%s "+format, append([]any{src.EpisodeID}, args...)...)
	}
	seg, err := feedDualSegment(dem, dual, vIdx, seekPts, logf)
	if err != nil {
		m.backend.Logf("vffmse dual play feed episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual play unavailable", http.StatusBadGateway)
		return
	}
	dual.close()

	vFrag := dual.videoFrag()
	aFrag := dual.audioFrag()
	if len(vFrag) == 0 {
		m.backend.Logf("vffmse dual play empty episode=%s pts=%.2f", src.EpisodeID, seekPts)
		http.Error(w, "vffmse dual play empty", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("X-Video-Bytes", strconv.Itoa(len(vFrag)))
	w.Header().Set("X-Audio-Bytes", strconv.Itoa(len(aFrag)))
	if seg.videoStartDtsSec >= 0 {
		w.Header().Set("X-Video-Start-Dts-Sec", strconv.FormatFloat(seg.videoStartDtsSec, 'f', 3, 64))
	}
	if dual.hasAudio() && seg.audioStartDtsSec >= 0 {
		w.Header().Set("X-Audio-Start-Dts-Sec", strconv.FormatFloat(seg.audioStartDtsSec, 'f', 3, 64))
	}
	if seg.nextKeyPtsSec >= 0 {
		w.Header().Set("X-Next-Key-Pts-Sec", strconv.FormatFloat(seg.nextKeyPtsSec, 'f', 3, 64))
	}
	if seg.nextKeyPtsTick >= 0 {
		w.Header().Set("X-Next-Key-Pts-Tick", strconv.FormatInt(seg.nextKeyPtsTick, 10))
	}
	if pt, err := m.parsedTable(r.Context(), src); err == nil && pt != nil && pt.DurationSec > 0 {
		w.Header().Set("X-Duration-Sec", strconv.FormatFloat(pt.DurationSec, 'f', 3, 64))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(vFrag)+len(aFrag)))
	_, _ = w.Write(vFrag)
	if len(aFrag) > 0 {
		_, _ = w.Write(aFrag)
	}
	m.backend.Logf("vffmse dual play episode=%s pts=%.2f video=%d audio=%d vStartDts=%.2f aStartDts=%.2f nextKeyPts=%.2f nextTick=%d",
		src.EpisodeID, seekPts, len(vFrag), len(aFrag), seg.videoStartDtsSec, seg.audioStartDtsSec, seg.nextKeyPtsSec, seg.nextKeyPtsTick)
}

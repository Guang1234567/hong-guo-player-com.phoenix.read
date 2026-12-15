// Package dual_buf_offset 是旧双 SB（分轨）通路：视频、音频各持一个单轨封装器（双 SourceBuffer），
// 复用父包 vffmse 的共享封装内核、双轨喂片规则与 seek 契约；两轨分片保持「片内归零 + 各自轨
// timestampOffset 按起点 DTS 秒拼轴」的旧口径。与 dual_buf_global（全局连续轴，两轨 tfdt 自带
// 绝对位置、前端 offset 均置 0）并列。
package dual_buf_offset

import (
	"net/http"
	"strconv"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse"
)

// Manager 聚合双 SB offset 链路的注入配置。base 为父包 vffmse 管理器，复用其 dll 目录、
// 日志端口与静态表缓存。
type Manager struct {
	base *vffmse.Manager
}

// NewManager 基于父包管理器构造双 SB offset 管理器。
func NewManager(base *vffmse.Manager) *Manager {
	return &Manager{base: base}
}

// Available 绑定就绪判定与父包同根。
func (m *Manager) Available() bool { return m.base.Available() }

// ServeDualInit 双轨 init 段：[videoInit][audioInit]；init 不含媒体包、无 tfdt，与全局轴通路一致。
func (m *Manager) ServeDualInit(w http.ResponseWriter, r *http.Request, src vffmse.Source) {
	dem, err := binding.OpenDemuxer(m.base.DllDir(), src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.base.Backend().Logf("vffmse-do init open episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse dual-offset init unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	dual, err := vffmse.NewDualMuxer(dem)
	if err != nil {
		m.base.Backend().Logf("vffmse-do init muxer episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse dual-offset init unavailable", http.StatusBadGateway)
		return
	}
	defer dual.Close()

	vInit := dual.VideoInit()
	aInit := dual.AudioInit()
	if len(vInit) == 0 {
		m.base.Backend().Logf("vffmse-do init empty episode=%s", src.EpisodeID)
		http.Error(w, "vffmse dual-offset init empty", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("X-Video-Bytes", strconv.Itoa(len(vInit)))
	w.Header().Set("X-Audio-Bytes", strconv.Itoa(len(aInit)))
	// 整集时长：静态样本表 mvhd/视频轨标称秒（已缓存，零额外回源）。empty_moov 的 init 段
	// mvhd duration=0，浏览器 MSE 派生不出 duration；回传该秒供前端 MediaSource .duration 赋值。
	if pt, perr := m.base.ParsedTable(r.Context(), src); perr != nil {
		m.base.Backend().Logf("vffmse-do init duration table episode=%s: %v", src.EpisodeID, perr)
	} else if pt != nil && pt.DurationSec > 0 {
		m.base.Backend().Logf("vffmse-do init duration episode=%s sec=%.2f vSamples=%d",
			src.EpisodeID, pt.DurationSec, len(pt.VideoTrack.Samples))
		w.Header().Set("X-Duration-Sec", strconv.FormatFloat(pt.DurationSec, 'f', 3, 64))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(vInit)+len(aInit)))
	_, _ = w.Write(vInit)
	if len(aInit) > 0 {
		_, _ = w.Write(aInit)
	}
	m.base.Backend().Logf("vffmse-do init episode=%s video=%d audio=%d", src.EpisodeID, len(vInit), len(aInit))
}

// ServeDualPlay 双轨一片：[videoFrag][audioFrag]。seek 契约、双轨喂片边界规则与全局轴通路一致；
// 分片取旧口径 VideoFrag/AudioFrag，回传各轨起点解码轴 DTS 秒，前端双 sb 各自设 offset 拼轴。
// 锚点头仅由视频轨产生（Next-Key-Pts-Sec / Next-Key-Pts-Tick）。
func (m *Manager) ServeDualPlay(w http.ResponseWriter, r *http.Request, src vffmse.Source, seekPts float64, seekTick int64) {
	dem, err := binding.OpenDemuxer(m.base.DllDir(), src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.base.Backend().Logf("vffmse-do play open episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-offset play unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		m.base.Backend().Logf("vffmse-do play video stream episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-offset play unavailable", http.StatusBadGateway)
		return
	}

	if err := vffmse.SeekTo(dem, vIdx, seekPts, seekTick); err != nil {
		m.base.Backend().Logf("vffmse-do play seek episode=%s pts=%.2f tick=%d: %v", src.EpisodeID, seekPts, seekTick, err)
		http.Error(w, "vffmse dual-offset play seek failed", http.StatusBadGateway)
		return
	}

	dual, err := vffmse.NewDualMuxer(dem)
	if err != nil {
		m.base.Backend().Logf("vffmse-do play muxer episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-offset play unavailable", http.StatusBadGateway)
		return
	}
	logf := func(format string, args ...any) {
		m.base.Backend().Logf("vffmse-do episode=%s "+format, append([]any{src.EpisodeID}, args...)...)
	}
	seg, err := vffmse.FeedDualSegment(dem, dual, vIdx, seekPts, logf)
	if err != nil {
		m.base.Backend().Logf("vffmse-do play feed episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-offset play unavailable", http.StatusBadGateway)
		return
	}
	dual.Close()

	vFrag := dual.VideoFrag()
	aFrag := dual.AudioFrag()
	if len(vFrag) == 0 {
		m.base.Backend().Logf("vffmse-do play empty episode=%s pts=%.2f", src.EpisodeID, seekPts)
		http.Error(w, "vffmse dual-offset play empty", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("X-Video-Bytes", strconv.Itoa(len(vFrag)))
	w.Header().Set("X-Audio-Bytes", strconv.Itoa(len(aFrag)))
	if seg.VideoStartDtsSec >= 0 {
		w.Header().Set("X-Video-Start-Dts-Sec", strconv.FormatFloat(seg.VideoStartDtsSec, 'f', 3, 64))
	}
	if dual.HasAudio() && seg.AudioStartDtsSec >= 0 {
		w.Header().Set("X-Audio-Start-Dts-Sec", strconv.FormatFloat(seg.AudioStartDtsSec, 'f', 3, 64))
	}
	if seg.NextKeyPtsSec >= 0 {
		w.Header().Set("X-Next-Key-Pts-Sec", strconv.FormatFloat(seg.NextKeyPtsSec, 'f', 3, 64))
	}
	if seg.NextKeyPtsTick >= 0 {
		w.Header().Set("X-Next-Key-Pts-Tick", strconv.FormatInt(seg.NextKeyPtsTick, 10))
	}
	if pt, err := m.base.ParsedTable(r.Context(), src); err == nil && pt != nil && pt.DurationSec > 0 {
		w.Header().Set("X-Duration-Sec", strconv.FormatFloat(pt.DurationSec, 'f', 3, 64))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(vFrag)+len(aFrag)))
	_, _ = w.Write(vFrag)
	if len(aFrag) > 0 {
		_, _ = w.Write(aFrag)
	}
	m.base.Backend().Logf("vffmse-do play episode=%s pts=%.2f video=%d audio=%d vStartDts=%.2f aStartDts=%.2f nextKeyPts=%.2f nextTick=%d",
		src.EpisodeID, seekPts, len(vFrag), len(aFrag), seg.VideoStartDtsSec, seg.AudioStartDtsSec, seg.NextKeyPtsSec, seg.NextKeyPtsTick)
}

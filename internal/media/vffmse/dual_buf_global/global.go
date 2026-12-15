// Package dual_buf_global 是双 SB 全局连续轴通路：视频、音频各持一个单轨封装器（双 SourceBuffer），
// 复用父包 vffmse 的共享封装内核、双轨喂片规则与 seek 契约；两轨分片各自把 tfdt 基准回写成整集
// 绝对位置（VideoGlobalFrag / AudioGlobalFrag），前端双 sb 的 timestampOffset 均置 0。
// 父包旧双 sb 通路保持「片内归零 + 各轨 offset 拼轴」不变。
package dual_buf_global

import (
	"net/http"
	"strconv"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse"
)

// Manager 聚合双 SB 全局轴链路的注入配置。base 为父包 vffmse 管理器，复用其 dll 目录、
// 日志端口与静态表缓存。
type Manager struct {
	base *vffmse.Manager
}

// NewManager 基于父包管理器构造双 SB 全局轴管理器。
func NewManager(base *vffmse.Manager) *Manager {
	return &Manager{base: base}
}

// Available 绑定就绪判定与父包同根。
func (m *Manager) Available() bool { return m.base.Available() }

// ServeInit 双轨 init 段：[videoInit][audioInit]；init 不含媒体包、无 tfdt，与旧双 sb 通路一致。
func (m *Manager) ServeInit(w http.ResponseWriter, r *http.Request, src vffmse.Source) {
	dem, err := binding.OpenDemuxer(m.base.DllDir(), src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.base.Backend().Logf("vffmse-dg init open episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse dual-global init unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	dual, err := vffmse.NewDualMuxer(dem)
	if err != nil {
		m.base.Backend().Logf("vffmse-dg init muxer episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse dual-global init unavailable", http.StatusBadGateway)
		return
	}
	defer dual.Close()

	vInit := dual.VideoInit()
	aInit := dual.AudioInit()
	if len(vInit) == 0 {
		m.base.Backend().Logf("vffmse-dg init empty episode=%s", src.EpisodeID)
		http.Error(w, "vffmse dual-global init empty", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("X-Video-Bytes", strconv.Itoa(len(vInit)))
	w.Header().Set("X-Audio-Bytes", strconv.Itoa(len(aInit)))
	// 整集时长：静态样本表标称秒，供前端 MediaSource .duration 赋值；取表失败不阻断 init。
	if pt, perr := m.base.ParsedTable(r.Context(), src); perr != nil {
		m.base.Backend().Logf("vffmse-dg init duration table episode=%s: %v", src.EpisodeID, perr)
	} else if pt != nil && pt.DurationSec > 0 {
		w.Header().Set("X-Duration-Sec", strconv.FormatFloat(pt.DurationSec, 'f', 3, 64))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(vInit)+len(aInit)))
	_, _ = w.Write(vInit)
	if len(aInit) > 0 {
		_, _ = w.Write(aInit)
	}
	m.base.Backend().Logf("vffmse-dg init episode=%s video=%d audio=%d", src.EpisodeID, len(vInit), len(aInit))
}

// ServePlay 双轨一片：[videoFrag][audioFrag]。seek 契约、双轨喂片边界规则与旧双 sb 通路一致；
// 唯一差异是两轨分片取全局轴回写版本，且不回传各轨起点 DTS 秒——前端双 sb offset 均置 0。
// 锚点头仅由视频轨产生（Next-Key-Pts-Sec / Next-Key-Pts-Tick）。
func (m *Manager) ServePlay(w http.ResponseWriter, r *http.Request, src vffmse.Source, seekPts float64, seekTick int64) {
	dem, err := binding.OpenDemuxer(m.base.DllDir(), src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.base.Backend().Logf("vffmse-dg play open episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-global play unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		m.base.Backend().Logf("vffmse-dg play video stream episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-global play unavailable", http.StatusBadGateway)
		return
	}

	if err := vffmse.SeekTo(dem, vIdx, seekPts, seekTick); err != nil {
		m.base.Backend().Logf("vffmse-dg play seek episode=%s pts=%.2f tick=%d: %v", src.EpisodeID, seekPts, seekTick, err)
		http.Error(w, "vffmse dual-global play seek failed", http.StatusBadGateway)
		return
	}

	dual, err := vffmse.NewDualMuxer(dem)
	if err != nil {
		m.base.Backend().Logf("vffmse-dg play muxer episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-global play unavailable", http.StatusBadGateway)
		return
	}
	logf := func(format string, args ...any) {
		m.base.Backend().Logf("vffmse-dg episode=%s "+format, append([]any{src.EpisodeID}, args...)...)
	}
	seg, err := vffmse.FeedDualSegment(dem, dual, vIdx, seekPts, logf)
	if err != nil {
		m.base.Backend().Logf("vffmse-dg play feed episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-global play unavailable", http.StatusBadGateway)
		return
	}
	dual.Close()

	vFrag := dual.VideoGlobalFrag()
	aFrag := dual.AudioGlobalFrag()
	if len(vFrag) == 0 {
		m.base.Backend().Logf("vffmse-dg play empty episode=%s pts=%.2f", src.EpisodeID, seekPts)
		http.Error(w, "vffmse dual-global play empty", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("X-Video-Bytes", strconv.Itoa(len(vFrag)))
	w.Header().Set("X-Audio-Bytes", strconv.Itoa(len(aFrag)))
	// 全局轴口径：两轨分片自带绝对基准，前端双 sb offset 置 0，不写 X-Video/Audio-Start-Dts-Sec。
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
	m.base.Backend().Logf("vffmse-dg play episode=%s pts=%.2f video=%d audio=%d nextKeyPts=%.2f nextTick=%d",
		src.EpisodeID, seekPts, len(vFrag), len(aFrag), seg.NextKeyPtsSec, seg.NextKeyPtsTick)
}

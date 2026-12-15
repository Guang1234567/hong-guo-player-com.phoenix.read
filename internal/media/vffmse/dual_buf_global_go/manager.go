package dual_buf_global_go

import (
	"net/http"
	"strconv"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// Manager 聚合纯 Go 双 SB 全局轴链路的注入配置；回源、解密、样本表解析与日志都经 Backend
// 端口由上层注入，本包不持有 ffmpeg 绑定或会话状态。
type Manager struct {
	backend Backend
}

// NewManager 基于上层 Backend 构造纯 Go 双 SB 全局轴管理器。
func NewManager(b Backend) *Manager {
	return &Manager{backend: b}
}

// ServeInit 双轨 init 段：[videoInit][audioInit]；init 不含媒体包、无 tfdt，与 ffmpeg 通路一致。
func (m *Manager) ServeInit(w http.ResponseWriter, r *http.Request, src Source) {
	pt, err := m.backend.ParsedMoov(r.Context(), src)
	if err != nil {
		m.backend.Logf("vffmse-dgg init moov episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse dual-global-go init unavailable", http.StatusBadGateway)
		return
	}
	if pt.VideoTrack == nil {
		m.backend.Logf("vffmse-dgg init no video track episode=%s", src.EpisodeID)
		http.Error(w, "vffmse dual-global-go init empty", http.StatusBadGateway)
		return
	}

	vInit := pt.VideoTrack.BuildInitSegment()
	var aInit []byte
	if pt.AudioTrack != nil {
		aInit = pt.AudioTrack.BuildInitSegment()
	}
	if len(vInit) == 0 {
		m.backend.Logf("vffmse-dgg init empty episode=%s", src.EpisodeID)
		http.Error(w, "vffmse dual-global-go init empty", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("X-Video-Bytes", strconv.Itoa(len(vInit)))
	w.Header().Set("X-Audio-Bytes", strconv.Itoa(len(aInit)))
	if pt.DurationSec > 0 {
		w.Header().Set("X-Duration-Sec", strconv.FormatFloat(pt.DurationSec, 'f', 3, 64))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(vInit)+len(aInit)))
	_, _ = w.Write(vInit)
	if len(aInit) > 0 {
		_, _ = w.Write(aInit)
	}
	m.backend.Logf("vffmse-dgg init episode=%s video=%d audio=%d", src.EpisodeID, len(vInit), len(aInit))
}

// ServePlay 双轨一片：[videoFrag][audioFrag]。seek 契约与 ffmpeg 双 SB 全局轴通路一致：
// seek_tick 为上一片边界关键帧 PTS 原始刻度（无损锚点，优先），否则 seek_pts 呈现秒换算。
// 分片 tfdt 取样本表整集绝对 Dts（全局连续轴），前端双 SB offset 置 0，不回传各轨起点 DTS 秒。
// 锚点头仅由视频轨产生（Next-Key-Pts-Sec / Next-Key-Pts-Tick）。
func (m *Manager) ServePlay(w http.ResponseWriter, r *http.Request, src Source, seekPts float64, seekTick int64) {
	pt, err := m.backend.ParsedMoov(r.Context(), src)
	if err != nil {
		m.backend.Logf("vffmse-dgg play moov episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-global-go play unavailable", http.StatusBadGateway)
		return
	}

	seg, ok := placeSegment(pt, seekPts, seekTick)
	if !ok || len(seg.vSamples) == 0 {
		m.backend.Logf("vffmse-dgg play empty episode=%s pts=%.2f tick=%d", src.EpisodeID, seekPts, seekTick)
		http.Error(w, "vffmse dual-global-go play empty", http.StatusBadGateway)
		return
	}

	vPayloads, err := m.plainPayloads(r.Context(), src, pt.VideoTrack, seg.vSamples)
	if err != nil {
		m.backend.Logf("vffmse-dgg play video payload episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse dual-global-go play unavailable", http.StatusBadGateway)
		return
	}

	var aFrag []byte
	if pt.AudioTrack != nil && len(seg.aSamples) > 0 {
		aPayloads, err := m.plainPayloads(r.Context(), src, pt.AudioTrack, seg.aSamples)
		if err != nil {
			m.backend.Logf("vffmse-dgg play audio payload episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
			http.Error(w, "vffmse dual-global-go play unavailable", http.StatusBadGateway)
			return
		}
		aFrag = mp4box.BuildMediaSegment(pt.AudioTrack.ID, 1, seg.aSamples, aPayloads)
	}

	vFrag := mp4box.BuildMediaSegment(pt.VideoTrack.ID, 1, seg.vSamples, vPayloads)
	if len(vFrag) == 0 {
		m.backend.Logf("vffmse-dgg play empty frag episode=%s pts=%.2f", src.EpisodeID, seekPts)
		http.Error(w, "vffmse dual-global-go play empty", http.StatusBadGateway)
		return
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("X-Video-Bytes", strconv.Itoa(len(vFrag)))
	w.Header().Set("X-Audio-Bytes", strconv.Itoa(len(aFrag)))
	if seg.nextKeyPtsSec >= 0 {
		w.Header().Set("X-Next-Key-Pts-Sec", strconv.FormatFloat(seg.nextKeyPtsSec, 'f', 3, 64))
	}
	if seg.nextKeyTick >= 0 {
		w.Header().Set("X-Next-Key-Pts-Tick", strconv.FormatInt(seg.nextKeyTick, 10))
	}
	if pt.DurationSec > 0 {
		w.Header().Set("X-Duration-Sec", strconv.FormatFloat(pt.DurationSec, 'f', 3, 64))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(vFrag)+len(aFrag)))
	_, _ = w.Write(vFrag)
	if len(aFrag) > 0 {
		_, _ = w.Write(aFrag)
	}
	m.backend.Logf("vffmse-dgg play episode=%s pts=%.2f video=%d audio=%d nextKeyPts=%.2f nextTick=%d",
		src.EpisodeID, seekPts, len(vFrag), len(aFrag), seg.nextKeyPtsSec, seg.nextKeyTick)
}

// Package single_buf_global 是单 SB 全局连续轴通路：复用父包 vffmse 的共享封装内核、喂片
// 规则与 seek 契约，仅在分片出口把 tfdt 基准回写成整集绝对位置（GlobalFragBytes），前端
// SourceBuffer 的 timestampOffset 恒置 0。父包旧单 sb 通路保持「片内归零 + offset 拼轴」不变。
package single_buf_global

import (
	"net/http"
	"strconv"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse"
)

// Manager 聚合单 SB 全局轴链路的注入配置。base 为父包 vffmse 管理器，复用其 dll 目录、
// 日志端口与静态表缓存；本包不另开回源/样本表缓存。
type Manager struct {
	base *vffmse.Manager
}

// NewManager 基于父包管理器构造单 SB 全局轴管理器。
func NewManager(base *vffmse.Manager) *Manager {
	return &Manager{base: base}
}

// Available 绑定就绪判定与父包同根。
func (m *Manager) Available() bool { return m.base.Available() }

// ServeInit init 段入口（ftyp+moov）：init 不含媒体包、无 tfdt，与旧通路一致。
func (m *Manager) ServeInit(w http.ResponseWriter, r *http.Request, src vffmse.Source) {
	dem, err := binding.OpenDemuxer(m.base.DllDir(), src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.base.Backend().Logf("vffmse-sg init open episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse single-global init unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	mx, err := vffmse.NewFragmentMuxer(dem)
	if err != nil {
		m.base.Backend().Logf("vffmse-sg init muxer episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse single-global init unavailable", http.StatusBadGateway)
		return
	}
	defer mx.Close()

	data := mx.InitBytes()
	if len(data) == 0 {
		m.base.Backend().Logf("vffmse-sg init empty episode=%s", src.EpisodeID)
		http.Error(w, "vffmse single-global init empty", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	// 整集时长：静态样本表标称秒，供前端 MediaSource .duration 赋值；取表失败不阻断 init。
	if pt, perr := m.base.ParsedTable(r.Context(), src); perr != nil {
		m.base.Backend().Logf("vffmse-sg init duration table episode=%s: %v", src.EpisodeID, perr)
	} else if pt != nil && pt.DurationSec > 0 {
		w.Header().Set("X-Duration-Sec", strconv.FormatFloat(pt.DurationSec, 'f', 3, 64))
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
	m.base.Backend().Logf("vffmse-sg init episode=%s bytes=%d", src.EpisodeID, len(data))
}

// ServePlay 全局轴按需播放入口：seek 契约、喂片边界规则与旧通路一致；唯一差异是分片取
// GlobalFragBytes（tfdt 回写整集绝对位置），且不回传起点 DTS 秒——前端 offset 恒 0。
//
// 锚点头仍保留：X-Next-Key-Pts-Sec / X-Next-Key-Pts-Tick 服务下一片 seek 锚点（呈现轴 PTS）。
func (m *Manager) ServePlay(w http.ResponseWriter, r *http.Request, src vffmse.Source, seekPts float64, seekTick int64) {
	dem, err := binding.OpenDemuxer(m.base.DllDir(), src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.base.Backend().Logf("vffmse-sg play open episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse single-global play unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		m.base.Backend().Logf("vffmse-sg play video stream episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse single-global play unavailable", http.StatusBadGateway)
		return
	}

	aIdx := -1
	if ai, err := dem.AudioStreamIndex(); err == nil {
		aIdx = ai
	}

	if err := vffmse.SeekTo(dem, vIdx, seekPts, seekTick); err != nil {
		m.base.Backend().Logf("vffmse-sg play seek episode=%s pts=%.2f tick=%d: %v", src.EpisodeID, seekPts, seekTick, err)
		http.Error(w, "vffmse single-global play seek failed", http.StatusBadGateway)
		return
	}

	mx, err := vffmse.NewFragmentMuxer(dem)
	if err != nil {
		m.base.Backend().Logf("vffmse-sg play muxer episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse single-global play unavailable", http.StatusBadGateway)
		return
	}
	defer mx.Close()

	segStartDtsSec, nextKeyPtsSec, nextKeyPtsTick, err := vffmse.FeedPlaySegment(dem, mx, vIdx, aIdx, seekPts, func(format string, args ...any) {
		m.base.Backend().Logf("vffmse-sg episode=%s pts=%.2f "+format,
			append([]any{src.EpisodeID, seekPts}, args...)...)
	})
	if err != nil {
		m.base.Backend().Logf("vffmse-sg play feed episode=%s pts=%.2f: %v", src.EpisodeID, seekPts, err)
		http.Error(w, "vffmse single-global play unavailable", http.StatusBadGateway)
		return
	}

	mx.Close() // 先关闭刷出库内缓冲，再剥离 moof/mdat 并回写全局基准。
	data := mx.GlobalFragBytes()
	if len(data) == 0 {
		m.base.Backend().Logf("vffmse-sg play empty episode=%s pts=%.2f", src.EpisodeID, seekPts)
		http.Error(w, "vffmse single-global play empty", http.StatusBadGateway)
		return
	}

	// 全局轴口径：分片自带绝对基准，前端 offset 置 0，不写 X-Seg-Start-Dts-Sec。
	if nextKeyPtsSec >= 0 {
		w.Header().Set("X-Next-Key-Pts-Sec", strconv.FormatFloat(nextKeyPtsSec, 'f', 3, 64))
	}
	if nextKeyPtsTick >= 0 {
		w.Header().Set("X-Next-Key-Pts-Tick", strconv.FormatInt(nextKeyPtsTick, 10))
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
	m.base.Backend().Logf("vffmse-sg play episode=%s pts=%.2f bytes=%d startDts=%.2f nextKeyPts=%.2f nextTick=%d",
		src.EpisodeID, seekPts, len(data), segStartDtsSec, nextKeyPtsSec, nextKeyPtsTick)
}

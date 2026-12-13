package vffmse

import (
	"net/http"
	"strconv"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// ServeInit init 段入口：新开 Demuxer 构建 fMP4 封装器，剥离 ftyp+moov 回吐。
// init 不含媒体包；每请求独立打开并关闭会话（方案甲）。
func (m *Manager) ServeInit(w http.ResponseWriter, r *http.Request, src Source) {
	dem, err := binding.OpenDemuxer(m.dllDir, src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		m.backend.Logf("vffmse init open episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse init unavailable", http.StatusBadGateway)
		return
	}
	defer dem.Close()

	mx, err := NewFragmentMuxer(dem)
	if err != nil {
		m.backend.Logf("vffmse init muxer episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vffmse init unavailable", http.StatusBadGateway)
		return
	}
	defer mx.Close()

	// ftyp+moov 在 write_header 后已落入缓冲；取完 init 再关闭写 trailer（mfra 剥离）。
	data := mx.InitBytes()
	if len(data) == 0 {
		m.backend.Logf("vffmse init empty episode=%s", src.EpisodeID)
		http.Error(w, "vffmse init empty", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
	m.backend.Logf("vffmse init episode=%s bytes=%d", src.EpisodeID, len(data))
}

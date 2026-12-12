package media

import (
	"net/http"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vff"
)

// toVffSource 把内部 streamEntry 投影为 vff 子包所需的 Source 视图。
// vff 路线在库内完成解封装/解密/封装，Go 侧不需要样本表或回源/解密端口。
func toVffSource(e *streamEntry) vff.Source {
	return vff.Source{
		SeriesID:   e.seriesID,
		EpisodeID:  e.episodeID,
		Definition: e.definition,
		Codec:      e.codec,
		URL:        e.url,
		BackupURL:  e.backupURL,
		AudioURL:    e.audioURL,
		KeyHex:     e.keyHex,
		ExpiresAt:  e.expiresAt,
	}
}

// ServeVFFPlay vff HTTP 入口：token 校验与编码 / 独立音轨兜底判定留在 media，
// 随后把 Source 交给 vff 子包管理器取复用会话并驱动 remux 流水线。
func (s *Service) ServeVFFPlay(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}
	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持播放", http.StatusNotImplemented)
		return
	}
	// 独立音轨仍走旧 ffmpeg 兜底，不进入 vff 库内 remux 链路。
	if entry.audioURL != "" {
		http.Error(w, "separate audio track unsupported in vff", http.StatusNotImplemented)
		return
	}
	if s.vff == nil || !s.vff.Available() {
		http.Error(w, "vff unavailable", http.StatusNotImplemented)
		return
	}
	s.vff.ServeSource(w, r, toVffSource(entry))
}

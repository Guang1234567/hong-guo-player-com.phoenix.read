package media

import (
	"context"
	"net/http"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vmp4"
)

// entryFromSource 用 vmp4 子包回传的 Source 视图重建内部 streamEntry 值，
// 复用现有回源 / moov 解析底层方法（这些方法仍面向内部结构）。
func entryFromSource(src vmp4.Source) *streamEntry {
	return &streamEntry{
		seriesID:   src.SeriesID,
		episodeID:  src.EpisodeID,
		definition: src.Definition,
		codec:      src.Codec,
		url:        src.URL,
		backupURL:  src.BackupURL,
		audioURL:   src.AudioURL,
		keyHex:     src.KeyHex,
		expiresAt:  src.ExpiresAt,
	}
}

// toVmp4Source 把内部 streamEntry 投影为 vmp4 子包所需的 Source 视图。
func toVmp4Source(e *streamEntry) vmp4.Source {
	return vmp4.Source{
		SeriesID:   e.seriesID,
		EpisodeID:  e.episodeID,
		Definition: e.definition,
		Codec:      e.codec,
		URL:        e.url,
		BackupURL:  e.backupURL,
		AudioURL:   e.audioURL,
		KeyHex:     e.keyHex,
		ExpiresAt:  e.expiresAt,
	}
}

// --- vmp4.Backend 适配：把 media 服务能力暴露给 vmp4 子包，反向不依赖 ---

// FetchSource 回源上游取字节区间，委托现有 fetchSourceRange 原语。
func (s *Service) FetchSource(ctx context.Context, src vmp4.Source, start, end int64) ([]byte, int64, error) {
	return s.fetchSourceRange(ctx, entryFromSource(src), start, end)
}

// Decryptor 按 keyHex 取复用解密器，适配为 vmp4.Decryptor 接口。
func (s *Service) Decryptor(keyHex string) (vmp4.Decryptor, error) {
	d, err := s.decryptorFor(keyHex)
	if err != nil || d == nil {
		return nil, err
	}
	return d, nil
}

// ParsedMoov 按需回源并解析样本表，委托现有 loadParsedMoov（结果缓存由 media 负责）。
func (s *Service) ParsedMoov(ctx context.Context, src vmp4.Source) (*mp4box.ParsedMp4, error) {
	return s.loadParsedMoov(ctx, entryFromSource(src))
}

// Logf 日志打点，对齐上层 logger.Printf。
func (s *Service) Logf(format string, args ...any) {
	s.logger.Printf(format, args...)
}

// ServeVMP4Play 方案 B HTTP 入口：token 校验与编码 / 音轨兜底判定留在 media，
// 随后把 Source 交给 vmp4 子包管理器做会话构建与字节 Range 分发。
func (s *Service) ServeVMP4Play(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}
	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持播放", http.StatusNotImplemented)
		return
	}
	// 独立音轨仍走旧 ffmpeg 兜底，不进入按需解密虚拟 MP4 链路。
	if entry.audioURL != "" {
		http.Error(w, "separate audio track unsupported in vmp4", http.StatusNotImplemented)
		return
	}
	s.vmp4.ServeSource(w, r, toVmp4Source(entry))
}

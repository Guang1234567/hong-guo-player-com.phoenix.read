package media

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffgo"
)

// entryFromVffGoSource 用 vffgo 子包回传的 Source 视图重建内部 streamEntry 值，
// 复用现有回源 / moov 解析底层方法（这些方法仍面向内部结构）。
func entryFromVffGoSource(src vffgo.Source) *streamEntry {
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

// toVffGoSource 把内部 streamEntry 投影为 vffgo 子包所需的 Source 视图。
func toVffGoSource(e *streamEntry) vffgo.Source {
	return vffgo.Source{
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

// vffgoBackend 把 media 服务能力适配为 vffgo.Backend。独立适配类型（而非 Service 直接
// 实现）是为了与 vmp4.Backend 的同名方法区分：两者 Source/Decryptor 类型不同，Service
// 上不能同时挂两套同名方法。
type vffgoBackend struct{ svc *Service }

// FetchSource 回源上游取字节区间，委托现有 fetchSourceRangeMeta 原语，一并返回上游总大小。
func (b vffgoBackend) FetchSource(ctx context.Context, src vffgo.Source, start, end int64) ([]byte, int64, int64, error) {
	t0 := time.Now()
	raw, base, total, err := b.svc.fetchSourceRangeMeta(ctx, entryFromVffGoSource(src), start, end)
	b.svc.logger.Printf("vffgo fetch episode=%s range=%d-%d bytes=%d took=%dms err=%v", src.EpisodeID, start, end, len(raw), time.Since(t0).Milliseconds(), err)
	return raw, base, total, err
}

// FetchStream 流式回源，委托现有 fetchSourceStream 原语；打点只反映建连到响应头耗时，
// 主体读流耗时由 serveRange 按块统计。
func (b vffgoBackend) FetchStream(ctx context.Context, src vffgo.Source, start, end int64) (io.ReadCloser, int64, error) {
	t0 := time.Now()
	rc, base, err := b.svc.fetchSourceStream(ctx, entryFromVffGoSource(src), start, end)
	if err != nil {
		b.svc.logger.Printf("vffgo fetch(stream) episode=%s range=%d-%d took=%dms err=%v", src.EpisodeID, start, end, time.Since(t0).Milliseconds(), err)
		return nil, 0, err
	}
	b.svc.logger.Printf("vffgo fetch(stream) episode=%s range=%d-%d stream-open took=%dms", src.EpisodeID, start, end, time.Since(t0).Milliseconds())
	return rc, base, nil
}

// Decryptor 按 keyHex 取复用解密器，适配为 vffgo.Decryptor 接口。
func (b vffgoBackend) Decryptor(keyHex string) (vffgo.Decryptor, error) {
	d, err := b.svc.decryptorFor(keyHex)
	if err != nil || d == nil {
		return nil, err
	}
	return d, nil
}

// ParsedMoov 按需回源并解析样本表，委托现有 loadParsedMoov（结果缓存由 media 负责）。
func (b vffgoBackend) ParsedMoov(ctx context.Context, src vffgo.Source) (*mp4box.ParsedMp4, error) {
	return b.svc.loadParsedMoov(ctx, entryFromVffGoSource(src))
}

// Logf 日志打点，对齐上层 logger.Printf。
func (b vffgoBackend) Logf(format string, args ...any) {
	b.svc.logger.Printf(format, args...)
}

// ServeVffGoPlay 无状态 HTTP 入口：每次请求现场按 token 查主表 entry 快照，做过期 / 私有编码 /
// 独立音轨准入判定后，把 Source 交给 vffgo 内核做计划构建与字节 Range 分发。后端不持有
// 每会话 listener 句柄，对齐 vmp4 分层。
func (s *Service) ServeVffGoPlay(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}
	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持播放", http.StatusNotImplemented)
		return
	}
	if entry.audioURL != "" {
		http.Error(w, "separate audio track unsupported in vffgo", http.StatusNotImplemented)
		return
	}
	s.vffgoCore.ServeSource(w, r, toVffGoSource(entry))
}

// DownloadVffGoOriginalShell 复用 vffgo 原壳计划把整集明文流式写入 w，返回上游原长。
// 壳（盒边界/偏移/间隙/总长度）原样保留，仅头部补丁 + span 就地解密，不重建 moov。
func (s *Service) DownloadVffGoOriginalShell(ctx context.Context, entry *streamEntry, w io.Writer) (int64, error) {
	return s.vffgoCore.DownloadOriginalShell(ctx, toVffGoSource(entry), w)
}

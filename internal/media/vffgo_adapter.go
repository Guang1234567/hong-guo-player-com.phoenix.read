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
	return b.svc.fetchSourceRangeMeta(ctx, entryFromVffGoSource(src), start, end)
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

// LookupSource 按 token 查主表 entry 并投影为 vffgo.Source，供子包控制面取快照与
// 数据面过期兜底回表；未命中返回 false。
func (b vffgoBackend) LookupSource(token string) (vffgo.Source, bool) {
	e, ok := b.svc.lookupEntry(token)
	if !ok {
		return vffgo.Source{}, false
	}
	return toVffGoSource(e), true
}

// Admit vffgo 准入判定：过期 / 私有编码 / 独立音轨。口径对齐 vmp4 ServeVMP4Play。
func (b vffgoBackend) Admit(src vffgo.Source) (bool, int, string) {
	if !src.ExpiresAt.IsZero() && time.Now().After(src.ExpiresAt) {
		return false, http.StatusNotFound, "stream token expired or not found"
	}
	if isUnsupportedCodec(src.Codec) {
		return false, http.StatusNotImplemented, "该清晰度为私有编码(bytevc2)，暂不支持播放"
	}
	if src.AudioURL != "" {
		return false, http.StatusNotImplemented, "separate audio track unsupported in vffgo"
	}
	return true, 0, ""
}

// OpenVffGoSession 建立一条 vffgo 外壳会话：按主表 entry 快照开独立随机端口子 mux，
// 返回媒体绝对地址与会话 token。转发给子包 Manager；api/binding 经此门面调用。
func (s *Service) OpenVffGoSession(ctx context.Context, token string) (mediaURL, sessionToken string, err error) {
	return s.vffgoCore.OpenSession(ctx, token)
}

// CloseVffGoSession 释放 vffgo 外壳会话：关闭 listener 并摘除句柄；内核会话与缓存不清。
func (s *Service) CloseVffGoSession(token string) {
	s.vffgoCore.CloseSession(token)
}

// DownloadVffGoOriginalShell 复用 vffgo 原壳计划把整集明文流式写入 w，返回上游原长。
// 壳（盒边界/偏移/间隙/总长度）原样保留，仅头部补丁 + span 就地解密，不重建 moov。
func (s *Service) DownloadVffGoOriginalShell(ctx context.Context, entry *streamEntry, w io.Writer) (int64, error) {
	return s.vffgoCore.DownloadOriginalShell(ctx, toVffGoSource(entry), w)
}

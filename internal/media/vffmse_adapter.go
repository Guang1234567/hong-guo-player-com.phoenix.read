package media

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse/dual_buf_global_go"
)

// vffMseEntry 用 vffmse 子包回传的 Source 视图重建内部 streamEntry 值，复用现有回源 /
// moov 解析底层方法。
func vffMseEntry(src vffmse.Source) *streamEntry {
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

// toVffMseSource 把内部 streamEntry 投影为 vffmse 子包所需的 Source 视图。
// 样本表仅用于关键帧/DTS 定位与接缝锚点；取包仍在库内 demux，Go 侧不做字节寻址回源。
func toVffMseSource(e *streamEntry) vffmse.Source {
	return vffmse.Source{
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

// lookupVffMseEntry 公共前置校验：token 命中且未过期、非私有编码、非独立音轨、
// vffmse 绑定就绪。返回 entry；不满足时已写响应并返回 nil。
func (s *Service) lookupVffMseEntry(w http.ResponseWriter, r *http.Request, token string) *streamEntry {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return nil
	}
	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持播放", http.StatusNotImplemented)
		return nil
	}
	// 独立音轨本期像 vff 一样直接 501 拒绝，不进入 vffmse 库内链路。
	if entry.audioURL != "" {
		http.Error(w, "separate audio track unsupported in vffmse", http.StatusNotImplemented)
		return nil
	}
	if s.vffmse == nil || !s.vffmse.Available() {
		http.Error(w, "vffmse unavailable", http.StatusNotImplemented)
		return nil
	}
	return entry
}

// ParsedMoovVffMse 按需回源并解析静态样本表，委托现有 loadParsedMoov（结果缓存由
// media 负责）；取表失败向上返回，由 vffmse play 回退库内现场 seek。
func (s *Service) ParsedMoovVffMse(ctx context.Context, src vffmse.Source) (*mp4box.ParsedMp4, error) {
	return s.loadParsedMoov(ctx, vffMseEntry(src))
}

// ServeVffMseInit vffmse init 段入口（ftyp+moov）。
func (s *Service) ServeVffMseInit(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	s.vffSingleOffset.ServeInit(w, r, toVffMseSource(entry))
}

// ServeVffMsePlay vffmse 按需播放入口。喂库契约为呈现轴 PTS（对齐 mpv demux_seek_lavf
// 喂 PTS + BACKWARD）：
//   - seek_tick 为上一片边界关键帧 PTS 的原始流刻度整数（续片锚点，无损回传，直接喂库，
//     不经秒浮点往返——往返会压低关键帧刻度致 BACKWARD 错退上一 GOP）；
//   - seek_pts 为目标呈现秒（进度条 currentTime 口径，起播/拖拽），后端按流 timebase 换算刻度。
//
// 分片起点回传走解码轴 DTS，仅用于 MSE timestampOffset 对齐，不作为 seek 入参。
func (s *Service) ServeVffMsePlay(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	seekPts := -1.0
	if raw := r.URL.Query().Get("seek_pts"); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 {
			seekPts = v
		}
	}
	seekTick := int64(-1)
	if raw := r.URL.Query().Get("seek_tick"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v >= 0 {
			seekTick = v
		}
	}
	s.vffSingleOffset.ServePlay(w, r, toVffMseSource(entry), seekPts, seekTick)
}

// ServeVffMseDualInit 双 sb 路线 init 入口（分轨双块）；准入与旧通路一致。
func (s *Service) ServeVffMseDualInit(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	s.vffDualOffset.ServeDualInit(w, r, toVffMseSource(entry))
}

// ServeVffMseDualPlay 双 sb 路线 play 入口（分轨双块）；seek 入参口径与旧通路一致：
// seek_tick 无损刻度锚点优先，否则 seek_pts 呈现秒换算。
func (s *Service) ServeVffMseDualPlay(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	seekPts := -1.0
	if raw := r.URL.Query().Get("seek_pts"); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 {
			seekPts = v
		}
	}
	seekTick := int64(-1)
	if raw := r.URL.Query().Get("seek_tick"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v >= 0 {
			seekTick = v
		}
	}
	s.vffDualOffset.ServeDualPlay(w, r, toVffMseSource(entry), seekPts, seekTick)
}

// parseVffMseGlobalSeek 解析 global 通路 play 请求的 seek_pts / seek_tick，口径与旧通路一致。
func parseVffMseGlobalSeek(r *http.Request) (float64, int64) {
	seekPts := -1.0
	if raw := r.URL.Query().Get("seek_pts"); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 {
			seekPts = v
		}
	}
	seekTick := int64(-1)
	if raw := r.URL.Query().Get("seek_tick"); raw != "" {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v >= 0 {
			seekTick = v
		}
	}
	return seekPts, seekTick
}

// ServeVffMseSingleGlobalInit 单 SB 全局轴 init 入口；准入与旧 vffmse 通路一致。
func (s *Service) ServeVffMseSingleGlobalInit(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	s.vffSingleGlobal.ServeInit(w, r, toVffMseSource(entry))
}

// ServeVffMseSingleGlobalPlay 单 SB 全局轴 play 入口。
func (s *Service) ServeVffMseSingleGlobalPlay(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	seekPts, seekTick := parseVffMseGlobalSeek(r)
	s.vffSingleGlobal.ServePlay(w, r, toVffMseSource(entry), seekPts, seekTick)
}

// ServeVffMseDualGlobalInit 双 SB 全局轴 init 入口。
func (s *Service) ServeVffMseDualGlobalInit(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	s.vffDualGlobal.ServeInit(w, r, toVffMseSource(entry))
}

// ServeVffMseDualGlobalPlay 双 SB 全局轴 play 入口。
func (s *Service) ServeVffMseDualGlobalPlay(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	seekPts, seekTick := parseVffMseGlobalSeek(r)
	s.vffDualGlobal.ServePlay(w, r, toVffMseSource(entry), seekPts, seekTick)
}

// --- 纯 Golang 双 SB 全局轴通路（dual_buf_global_go）适配 -------------------------------

// dggEntry 用纯 Go 子包回传的 Source 视图重建内部 streamEntry，复用现有回源/moov 解析原语。
func dggEntry(src dual_buf_global_go.Source) *streamEntry {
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

// toDggSource 把内部 streamEntry 投影为纯 Go 子包所需的 Source 视图。
func toDggSource(e *streamEntry) dual_buf_global_go.Source {
	return dual_buf_global_go.Source{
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

// dggBackend 把 media 服务能力适配为 dual_buf_global_go.Backend；纯 Go 通路不依赖 ffmpeg
// 绑定，故适配器不暴露 Available 判定。
type dggBackend struct{ svc *Service }

// FetchSource 回源上游取字节区间，委托现有 fetchSourceRange 原语。
func (b dggBackend) FetchSource(ctx context.Context, src dual_buf_global_go.Source, start, end int64) ([]byte, int64, error) {
	return b.svc.fetchSourceRange(ctx, dggEntry(src), start, end)
}

// Decryptor 按 keyHex 取复用解密器，适配为子包 Decryptor 接口。
func (b dggBackend) Decryptor(keyHex string) (dual_buf_global_go.Decryptor, error) {
	d, err := b.svc.decryptorFor(keyHex)
	if err != nil || d == nil {
		return nil, err
	}
	return d, nil
}

// ParsedMoov 按需回源并解析样本表，委托现有 loadParsedMoov（结果缓存由 media 负责）。
func (b dggBackend) ParsedMoov(ctx context.Context, src dual_buf_global_go.Source) (*mp4box.ParsedMp4, error) {
	return b.svc.loadParsedMoov(ctx, dggEntry(src))
}

// Logf 日志打点，对齐上层 logger.Printf。
func (b dggBackend) Logf(format string, args ...any) {
	b.svc.logger.Printf(format, args...)
}

// lookupVffMseGoEntry 纯 Go MSE 通路准入：token 命中且未过期、非私有编码、非独立音轨；
// 与 lookupVffMseEntry 的区别是不查 ffmpeg 绑定就绪（本通路不开 cgo、不依赖 dll）。
func (s *Service) lookupVffMseGoEntry(w http.ResponseWriter, r *http.Request, token string) *streamEntry {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return nil
	}
	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持播放", http.StatusNotImplemented)
		return nil
	}
	if entry.audioURL != "" {
		http.Error(w, "separate audio track unsupported in vffmse", http.StatusNotImplemented)
		return nil
	}
	return entry
}

// ServeVffMseDualGlobalGoInit 纯 Go 双 SB 全局轴 init 入口。
func (s *Service) ServeVffMseDualGlobalGoInit(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseGoEntry(w, r, token)
	if entry == nil {
		return
	}
	s.vffDualGlobalGo.ServeInit(w, r, toDggSource(entry))
}

// ServeVffMseDualGlobalGoPlay 纯 Go 双 SB 全局轴 play 入口；seek 入参口径与 ffmpeg global 通路一致。
func (s *Service) ServeVffMseDualGlobalGoPlay(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseGoEntry(w, r, token)
	if entry == nil {
		return
	}
	seekPts, seekTick := parseVffMseGlobalSeek(r)
	s.vffDualGlobalGo.ServePlay(w, r, toDggSource(entry), seekPts, seekTick)
}

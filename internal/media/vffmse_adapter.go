package media

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse"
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
	s.vffmse.ServeInit(w, r, toVffMseSource(entry))
}

// ServeVffMsePlay vffmse 按需播放入口。全链路统一解码轴 DTS：query seek_dts 为目标关键帧
// DTS 秒（续片锚点来自上一片边界帧；进度条重建入口由前端把 currentTime 作为目标秒传入，
// 后端现场库 seek 落点）。只保留 seek_dts 一条解码轴参数，不再设第二轴。
func (s *Service) ServeVffMsePlay(w http.ResponseWriter, r *http.Request, token string) {
	entry := s.lookupVffMseEntry(w, r, token)
	if entry == nil {
		return
	}
	seekDts := -1.0
	if raw := r.URL.Query().Get("seek_dts"); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil && v >= 0 {
			seekDts = v
		}
	}
	s.vffmse.ServePlay(w, r, toVffMseSource(entry), seekDts)
}

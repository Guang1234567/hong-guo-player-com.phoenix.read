package media

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// ServeVMP4 方案 B：对外伪装成完整明文渐进 MP4，按浏览器字节 Range 按需回源解密样本。
// 不建 MSE，原生 <video>.src 直喂即可解码并支持原生拖动进度条。
func (s *Service) ServeVMP4(w http.ResponseWriter, r *http.Request, token string) {
	dbgStart := time.Now()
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
	s.logger.Printf("vmp4 req episode=%s range=%s", entry.episodeID, r.Header.Get("Range"))

	se, err := s.vmp4Session(r.Context(), entry)
	if err != nil {
		http.Error(w, "moov unavailable", http.StatusNotFound)
		return
	}
	s.logger.Printf("vmp4 session ready episode=%s %s", entry.episodeID, time.Since(dbgStart).Round(time.Millisecond))
	total := se.TotalBytes()
	if total == 0 {
		http.Error(w, "empty media", http.StatusNotFound)
		return
	}

	rng := parseByteRange(r.Header.Get("Range"), total)
	if rng.bad {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		http.Error(w, "range unsatisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}

	// 本次请求的样本来源计数，经 ctx 传到批量取明文链路；响应头与访问日志据此打印命中层级。
	ctx, stat := WithVmp4SourceStat(r.Context())

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=1800")

	// 无 Range：整集流式分块回吐，写一批刷新一批，不在内存拼装整集明文。
	// 来源在回吐过程中才产生，响应头已先行发出，这里标记 stream；来源计数见后端日志。
	if !rng.valid {
		w.Header().Set("X-VMP4-Cache", "stream")
		w.Header().Set("Content-Length", strconv.FormatInt(int64(total), 10))
		w.WriteHeader(http.StatusOK)
		s.logger.Printf("vmp4 response header sent 200 episode=%s %s", entry.episodeID, time.Since(dbgStart).Round(time.Millisecond))
		if err := se.writeFull(ctx, w, s); err != nil {
			s.logger.Printf("vmp4 response full stream failed (episode=%s): %v", entry.episodeID, err)
		}
		return
	}

	// 开放区间（bytes=L-）：流式分批回吐，出一批刷新一批，不等整集取齐，首帧只依赖
	// 头部一批样本。来源在回吐过程中才产生，响应头先行发出，标记 stream。
	if rng.open {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.lo, total-1, total))
		w.Header().Set("Content-Length", strconv.FormatInt(int64(total-rng.lo), 10))
		w.Header().Set("X-VMP4-Cache", "stream")
		w.WriteHeader(http.StatusPartialContent)
		s.logger.Printf("vmp4 header sent 206 episode=%s %s", entry.episodeID, time.Since(dbgStart).Round(time.Millisecond))
		if err := se.streamRange(ctx, w, s, rng.lo, total-1); err != nil {
			s.logger.Printf("vmp4 stream failed (episode=%s): %v", entry.episodeID, err)
		}
		return
	}

	// 闭合区间：只取请求区间，量小，内存切片后一次性回写。先取完样本计数，再写来源头。
	body, err := se.readRange(ctx, s, rng.lo, rng.hi)
	if err != nil {
		if errors.Is(err, ErrRangeUnsatisfiable) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
			http.Error(w, "range unsatisfiable", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		s.logger.Printf("vmp4 read failed (episode=%s): %v", entry.episodeID, err)
		http.Error(w, "vmp4 read failed", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.lo, rng.hi, total))
	w.Header().Set("Content-Length", strconv.FormatInt(int64(len(body)), 10))
	w.Header().Set("X-VMP4-Cache", stat.String())
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(body)
}

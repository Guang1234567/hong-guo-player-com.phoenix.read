package vffgo

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// ServeSource 原样代理入口：对外伪装成上游结构原样的明文渐进 MP4，按浏览器字节 Range
// 按需回源、按 span 区间就地解密样本。不建 MSE，原生 <video>.src 直喂即可解码并支持原生拖动进度条。
//
// token → Source 的解析、过期与编码兜底判定由上层完成；本方法只负责计划构建与
// 字节 Range 分发。
func (m *Manager) ServeSource(w http.ResponseWriter, r *http.Request, src Source) {
	dbgStart := time.Now()
	m.backend.Logf("vffgo req episode=%s range=%s", src.EpisodeID, r.Header.Get("Range"))

	plan, err := m.session(r.Context(), src)
	if err != nil {
		http.Error(w, "moov unavailable", http.StatusNotFound)
		return
	}
	m.backend.Logf("vffgo plan ready episode=%s %s", src.EpisodeID, time.Since(dbgStart).Round(time.Millisecond))
	total := plan.totalBytes()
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

	// 本次请求的 ctx 用于链路取消透传。
	ctx := r.Context()

	logDiag := func() {
		m.backend.Logf("vffgo cache diag episode=%s %s", src.EpisodeID, m.cacheDiag())
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=1800")

	flush, _ := w.(http.Flusher)

	// 无 Range：整集流式回吐，写一批刷新一批，不在内存拼装整集明文。
	if !rng.valid {
		w.Header().Set("X-vffgo-Cache", "stream")
		w.Header().Set("Content-Length", strconv.FormatInt(int64(total), 10))
		w.WriteHeader(http.StatusOK)
		m.backend.Logf("vffgo response header sent 200 episode=%s %s", src.EpisodeID, time.Since(dbgStart).Round(time.Millisecond))
		if err := plan.serveRange(ctx, m, 0, total-1, w, flush); err != nil {
			m.backend.Logf("vffgo response full stream failed (episode=%s): %v", src.EpisodeID, err)
		}
		logDiag()
		return
	}

	// 开放区间（bytes=L-）：流式分批回吐，出一批刷新一批，不等整集取齐，首帧只依赖头部一批样本。
	if rng.open {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.lo, total-1, total))
		w.Header().Set("Content-Length", strconv.FormatInt(int64(total-rng.lo), 10))
		w.Header().Set("X-vffgo-Cache", "stream")
		w.WriteHeader(http.StatusPartialContent)
		m.backend.Logf("vffgo header sent 206 episode=%s %s", src.EpisodeID, time.Since(dbgStart).Round(time.Millisecond))
		if err := plan.serveRange(ctx, m, rng.lo, total-1, w, flush); err != nil {
			m.backend.Logf("vffgo stream failed (episode=%s): %v", src.EpisodeID, err)
		}
		logDiag()
		return
	}

	// 闭合区间：只取请求区间，量小，内存切片后一次性回写。
	body, err := plan.readRange(ctx, m, rng.lo, rng.hi)
	if err != nil {
		if errors.Is(err, ErrRangeUnsatisfiable) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
			http.Error(w, "range unsatisfiable", http.StatusRequestedRangeNotSatisfiable)
			return
		}
		m.backend.Logf("vffgo read failed (episode=%s): %v", src.EpisodeID, err)
		http.Error(w, "vffgo read failed", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.lo, rng.hi, total))
	w.Header().Set("Content-Length", strconv.FormatInt(int64(len(body)), 10))
	w.Header().Set("X-vffgo-Cache", "stream")
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(body)
	logDiag()
}

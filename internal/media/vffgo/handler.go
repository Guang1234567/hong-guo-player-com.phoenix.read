package vffgo

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
)

// ServeSource 方案 B 入口：对外伪装成完整明文渐进 MP4，按浏览器字节 Range 按需回源
// 解密样本。不建 MSE，原生 <video>.src 直喂即可解码并支持原生拖动进度条。
//
// token → Source 的解析、过期与编码兜底判定由上层完成；本方法只负责会话构建与
// 字节 Range 分发。
func (m *Manager) ServeSource(w http.ResponseWriter, r *http.Request, src Source) {
	dbgStart := time.Now()
	m.backend.Logf("vffgo req episode=%s range=%s", src.EpisodeID, r.Header.Get("Range"))

	se, err := m.session(r.Context(), src)
	if err != nil {
		http.Error(w, "moov unavailable", http.StatusNotFound)
		return
	}
	m.backend.Logf("vffgo session ready episode=%s %s", src.EpisodeID, time.Since(dbgStart).Round(time.Millisecond))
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
	ctx, stat := WithVffgoSourceStat(r.Context())

	logDiag := func() {
		m.backend.Logf("vffgo cache diag episode=%s %s", src.EpisodeID, m.cacheDiag())
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=1800")

	// 无 Range：整集流式分块回吐，写一批刷新一批，不在内存拼装整集明文。
	// 来源在回吐过程中才产生，响应头已先行发出，这里标记 stream；来源计数见后端日志。
	if !rng.valid {
		w.Header().Set("X-vffgo-Cache", "stream")
		w.Header().Set("Content-Length", strconv.FormatInt(int64(total), 10))
		w.WriteHeader(http.StatusOK)
		m.backend.Logf("vffgo response header sent 200 episode=%s %s", src.EpisodeID, time.Since(dbgStart).Round(time.Millisecond))
		if err := se.writeFull(ctx, w, m); err != nil {
			m.backend.Logf("vffgo response full stream failed (episode=%s): %v", src.EpisodeID, err)
		}
		logDiag()
		return
	}

	// 开放区间（bytes=L-）：流式分批回吐，出一批刷新一批，不等整集取齐，首帧只依赖
	// 头部一批样本。来源在回吐过程中才产生，响应头先行发出，标记 stream。
	if rng.open {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", rng.lo, total-1, total))
		w.Header().Set("Content-Length", strconv.FormatInt(int64(total-rng.lo), 10))
		w.Header().Set("X-vffgo-Cache", "stream")
		w.WriteHeader(http.StatusPartialContent)
		m.backend.Logf("vffgo header sent 206 episode=%s %s", src.EpisodeID, time.Since(dbgStart).Round(time.Millisecond))
		if err := se.streamRange(ctx, w, m, rng.lo, total-1); err != nil {
			m.backend.Logf("vffgo stream failed (episode=%s): %v", src.EpisodeID, err)
		}
		logDiag()
		return
	}

	// 闭合区间：只取请求区间，量小，内存切片后一次性回写。先取完样本计数，再写来源头。
	body, err := se.readRange(ctx, m, rng.lo, rng.hi)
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
	w.Header().Set("X-vffgo-Cache", stat.String())
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(body)
	logDiag()
}

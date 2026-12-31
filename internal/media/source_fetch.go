package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// 对齐 MyDouyin 代理层（internal/media/proxy.go）的回源自救口径：
// 后端只在本次 resolve 已下发的候选 URL（主+备）范围内自救，不重新签名；
// 真正过期重签交回前端重走 resolve。

const (
	// sourceRetryMax 除首次外，同一候选 URL 对网络抖动 / 502/503/504 的额外重试次数（对齐 proxyRetryMax=2）。
	sourceRetryMax = 2
	// sourceRetryDelay 同候选退避间隔（对齐 proxyRetryDelay=300ms）。
	sourceRetryDelay = 300 * time.Millisecond
)

// isRetryableUpstreamStatus 瞬时上游状态：同 URL 退避再试（502/503/504，对齐 isRetryableUpstreamStatus）。
func isRetryableUpstreamStatus(code int) bool {
	return code == http.StatusBadGateway || code == http.StatusServiceUnavailable || code == http.StatusGatewayTimeout
}

// isRetryablePreflightStatus 可换下一个候选源再试：403/404/410/>=500（对齐 isRetryablePreflightStatus）。
func isRetryablePreflightStatus(code int) bool {
	return code == http.StatusForbidden || code == http.StatusNotFound || code == http.StatusGone || code >= 500
}

// candidateSourceURLs 主 URL 优先，backupURL 作为备选；去重。
func candidateSourceURLs(entry *streamEntry) []string {
	urls := []string{entry.url}
	if entry.backupURL != "" && entry.backupURL != entry.url {
		urls = append(urls, entry.backupURL)
	}
	return urls
}

// sleepRetry 退避等待，ctx 取消则中止。返回 false 表示已取消、不再重试。
func sleepRetry(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(sourceRetryDelay):
		return true
	}
}

// fetchSourceRange 回源上游取 [start,end] 字节（密文或明文），主+备候选自救。
// 返回数据与 Content-Range 对齐后的实际起始偏移；CDN 忽略 Range（200 且无 CR）时按前端策略报错，
// 避免样本整体错位。vmp4 按需解密与旧 MSE 兜底链路共用此回源原语，由 Backend.FetchSource 暴露给 vmp4 子包。
func (s *Service) fetchSourceRange(ctx context.Context, entry *streamEntry, start, end int64) ([]byte, int64, error) {
	body, base, _, err := s.fetchSourceRangeMeta(ctx, entry, start, end)
	return body, base, err
}

// fetchSourceRangeMeta 同 fetchSourceRange，额外返回 Content-Range 解析出的上游总字节数 total；
// 无 Content-Range 或 total 不可解析时 total 取 0（调用方按需兜底）。供需要文件总大小的原样代理通路使用。
func (s *Service) fetchSourceRangeMeta(ctx context.Context, entry *streamEntry, start, end int64) (body []byte, base int64, total int64, err error) {
	var lastErr error
	fetchStart := time.Now()
	for _, target := range candidateSourceURLs(entry) {
		body, base, total, terminal, e := s.fetchOneRangeMeta(ctx, target, start, end)
		if terminal {
			return nil, 0, 0, e
		}
		if e == nil {
			return body, base, total, nil
		}
		lastErr = e
	}
	s.logger.Printf("upstream range %d-%d FAILED: %v (%s)", start, end, lastErr, time.Since(fetchStart).Round(time.Millisecond))
	return nil, 0, 0, lastErr
}

// fetchOneRangeMeta 单个候选 URL 的回源：网络抖动 / 502/503/504 同 URL 退避重试；其余非 2xx 按状态码判定
// 是否可换下一个候选。terminal=true 表示不可重试（416 或其他不可恢复 4xx），外层直接中断。
func (s *Service) fetchOneRangeMeta(ctx context.Context, target string, start, end int64) (body []byte, base, total int64, terminal bool, err error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return nil, 0, 0, true, ctx.Err()
		}
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if e != nil {
			return nil, 0, 0, true, e
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36")
		res, doErr := s.httpClient.Do(req)
		if doErr != nil {
			lastErr = doErr
			if attempt < sourceRetryMax && sleepRetry(ctx) {
				continue
			}
			return nil, 0, 0, false, lastErr
		}
		body, readErr := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if readErr != nil {
			lastErr = readErr
			if attempt < sourceRetryMax && sleepRetry(ctx) {
				continue
			}
			return nil, 0, 0, false, lastErr
		}
		switch {
		case res.StatusCode == http.StatusRequestedRangeNotSatisfiable:
			return nil, 0, 0, true, errors.New("range unsatisfiable (416)")
		case isRetryableUpstreamStatus(res.StatusCode):
			lastErr = fmt.Errorf("upstream HTTP %d", res.StatusCode)
			if attempt < sourceRetryMax && sleepRetry(ctx) {
				continue
			}
			return nil, 0, 0, false, lastErr
		case res.StatusCode < 200 || res.StatusCode >= 300:
			terminal = !isRetryablePreflightStatus(res.StatusCode)
			return nil, 0, 0, terminal, fmt.Errorf("upstream HTTP %d", res.StatusCode)
		}
		actualStart := start
		if cr := res.Header.Get("Content-Range"); cr != "" {
			actualStart, total = parseContentRangeMeta(cr)
		} else if res.StatusCode != http.StatusOK && start != 0 {
			return nil, 0, 0, false, errors.New("CDN ignored Range request (200 without Content-Range)")
		}
		if total <= 0 && res.ContentLength > 0 {
			total = res.ContentLength
		}
		return body, actualStart, total, false, nil
	}
}

// parseContentRangeMeta 解析 Content-Range（形如 "bytes 0-9/36"）的起始偏移与总大小；
// 缺省或非法时 base=0、total=0，由调用方兜底。
func parseContentRangeMeta(cr string) (base, total int64) {
	if slash := strings.LastIndexByte(cr, '/'); slash >= 0 {
		raw := strings.TrimSpace(cr[slash+1:])
		if raw != "" && raw != "*" {
			if v, err := strconv.ParseInt(raw, 10, 64); err == nil {
				total = v
			}
		}
	}
	rangePart := cr
	if space := strings.IndexByte(cr, ' '); space >= 0 {
		rangePart = cr[space+1:]
	}
	if dash := strings.IndexByte(rangePart, '-'); dash > 0 {
		if v, err := strconv.ParseInt(strings.TrimSpace(rangePart[:dash]), 10, 64); err == nil {
			base = v
		}
	}
	return base, total
}

// fetchSourceStream 回源上游取 [start,end] 字节，返回可顺序读取的响应体（不整段读进内存），
// 以及与 Content-Range 对齐后的实际起始偏移 base；调用方负责关闭 body。主+备候选自救；
// CDN 忽略 Range（200 且无 Content-Range）时按既有策略报错。供整集流式落盘管道使用。
func (s *Service) fetchSourceStream(ctx context.Context, entry *streamEntry, start, end int64) (io.ReadCloser, int64, error) {
	var lastErr error
	for _, target := range candidateSourceURLs(entry) {
		rc, base, terminal, e := s.fetchOneStream(ctx, target, start, end)
		if terminal {
			return nil, 0, e
		}
		if e == nil {
			return rc, base, nil
		}
		lastErr = e
	}
	return nil, 0, lastErr
}

// fetchOneStream 单个候选 URL 的流式回源，口径同 fetchOneRangeMeta；body 一旦返回给调用方即不再重试。
func (s *Service) fetchOneStream(ctx context.Context, target string, start, end int64) (io.ReadCloser, int64, bool, error) {
	var lastErr error
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return nil, 0, true, ctx.Err()
		}
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if e != nil {
			return nil, 0, true, e
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36")
		res, doErr := s.httpClient.Do(req)
		if doErr != nil {
			lastErr = doErr
			if attempt < sourceRetryMax && sleepRetry(ctx) {
				continue
			}
			return nil, 0, false, lastErr
		}
		switch {
		case res.StatusCode == http.StatusRequestedRangeNotSatisfiable:
			_ = res.Body.Close()
			return nil, 0, true, errors.New("range unsatisfiable (416)")
		case isRetryableUpstreamStatus(res.StatusCode):
			_ = res.Body.Close()
			lastErr = fmt.Errorf("upstream HTTP %d", res.StatusCode)
			if attempt < sourceRetryMax && sleepRetry(ctx) {
				continue
			}
			return nil, 0, false, lastErr
		case res.StatusCode < 200 || res.StatusCode >= 300:
			_ = res.Body.Close()
			terminal := !isRetryablePreflightStatus(res.StatusCode)
			return nil, 0, terminal, fmt.Errorf("upstream HTTP %d", res.StatusCode)
		}
		actualStart := start
		if cr := res.Header.Get("Content-Range"); cr != "" {
			if parts := strings.SplitN(cr, "-", 2); len(parts) == 2 {
				if idx := strings.Index(parts[0], " "); idx >= 0 {
					if v, err := strconv.ParseInt(strings.TrimSpace(parts[0][idx+1:]), 10, 64); err == nil {
						actualStart = v
					}
				}
			}
		} else if res.StatusCode != http.StatusOK && start != 0 {
			_ = res.Body.Close()
			return nil, 0, false, errors.New("CDN ignored Range request (200 without Content-Range)")
		}
		return res.Body, actualStart, false, nil
	}
}

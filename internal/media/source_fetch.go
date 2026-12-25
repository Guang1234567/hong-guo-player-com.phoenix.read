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

// fetchSourceRange 回源上游取 [start,end] 字节（密文或明文），backupURL 依次重试。
// 返回数据与 Content-Range 对齐后的实际起始偏移；CDN 忽略 Range（200 且无 CR）时按前端策略报错，
// 避免样本整体错位。vmp4 按需解密与旧 MSE 兜底链路共用此回源原语，由 Backend.FetchSource 暴露给 vmp4 子包。
func (s *Service) fetchSourceRange(ctx context.Context, entry *streamEntry, start, end int64) ([]byte, int64, error) {
	body, base, _, err := s.fetchSourceRangeMeta(ctx, entry, start, end)
	return body, base, err
}

// fetchSourceRangeMeta 同 fetchSourceRange，额外返回 Content-Range 解析出的上游总字节数 total；
// 无 Content-Range 或 total 不可解析时 total 取 0（调用方按需兜底）。供需要文件总大小的原样代理通路使用。
func (s *Service) fetchSourceRangeMeta(ctx context.Context, entry *streamEntry, start, end int64) (body []byte, base int64, total int64, err error) {
	urls := []string{entry.url}
	if entry.backupURL != "" && entry.backupURL != entry.url {
		urls = append(urls, entry.backupURL)
	}
	var lastErr error
	fetchStart := time.Now()
	for _, target := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36")
		res, err := s.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if res.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			lastErr = errors.New("range unsatisfiable (416)")
			continue
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			lastErr = fmt.Errorf("upstream HTTP %d", res.StatusCode)
			continue
		}
		actualStart := start
		if cr := res.Header.Get("Content-Range"); cr != "" {
			actualStart, total = parseContentRangeMeta(cr)
		} else if res.StatusCode != http.StatusOK && start != 0 {
			lastErr = errors.New("CDN ignored Range request (200 without Content-Range)")
			continue
		}
		if total <= 0 && res.ContentLength > 0 {
			total = res.ContentLength
		}
		//s.logger.Printf("upstream range %d-%d -> HTTP %d, %dB, %s", start, end, res.StatusCode, len(body), time.Since(fetchStart).Round(time.Millisecond))
		return body, actualStart, total, nil
	}
	s.logger.Printf("upstream range %d-%d FAILED: %v (%s)", start, end, lastErr, time.Since(fetchStart).Round(time.Millisecond))
	return nil, 0, 0, lastErr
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
// 以及与 Content-Range 对齐后的实际起始偏移 base；调用方负责关闭 body。backupURL 依次重试；
// CDN 忽略 Range（200 且无 Content-Range）时按既有策略报错。供整集流式落盘管道使用。
func (s *Service) fetchSourceStream(ctx context.Context, entry *streamEntry, start, end int64) (io.ReadCloser, int64, error) {
	urls := []string{entry.url}
	if entry.backupURL != "" && entry.backupURL != entry.url {
		urls = append(urls, entry.backupURL)
	}
	var lastErr error
	for _, target := range urls {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
		req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36")
		res, err := s.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if res.StatusCode == http.StatusRequestedRangeNotSatisfiable {
			_ = res.Body.Close()
			lastErr = errors.New("range unsatisfiable (416)")
			continue
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			_ = res.Body.Close()
			lastErr = fmt.Errorf("upstream HTTP %d", res.StatusCode)
			continue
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
			lastErr = errors.New("CDN ignored Range request (200 without Content-Range)")
			continue
		}
		return res.Body, actualStart, nil
	}
	return nil, 0, lastErr
}

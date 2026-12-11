package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// cacheSource 单个样本明文的命中来源。
type cacheSource int

const (
	srcMiss cacheSource = iota // 未命中
	srcMem                     // 内存 LRU 命中
	srcDisk                    // 磁盘缓存命中
	srcCDN                     // 回源 CDN 解密
)

// Vmp4SourceStat 统计一次 vmp4 请求内各来源的样本数，供访问日志打印。
// 批量回源路径存在并发 goroutine，计数用原子整数无锁自增，不引入互斥锁。
type Vmp4SourceStat struct {
	mem  atomic.Int64
	disk atomic.Int64
	cdn  atomic.Int64
}

func (st *Vmp4SourceStat) add(src cacheSource) {
	if st == nil {
		return
	}
	switch src {
	case srcMem:
		st.mem.Add(1)
	case srcDisk:
		st.disk.Add(1)
	case srcCDN:
		st.cdn.Add(1)
	}
}

// String 输出 `mem:12 disk:0 cdn:3` 形式，便于日志阅读。
func (st *Vmp4SourceStat) String() string {
	if st == nil {
		return "-"
	}
	return fmt.Sprintf("mem:%d disk:%d cdn:%d", st.mem.Load(), st.disk.Load(), st.cdn.Load())
}

type vmp4SourceKey struct{}

// WithVmp4SourceStat 在 ctx 上挂一个来源统计器，返回带统计器的 ctx 与该统计器；
// 未挂载时链路打点为静默空操作。
func WithVmp4SourceStat(ctx context.Context) (context.Context, *Vmp4SourceStat) {
	st := &Vmp4SourceStat{}
	return context.WithValue(ctx, vmp4SourceKey{}, st), st
}

// vmp4SourceStatFromCtx 取出 ctx 上的统计器；未挂载返回 nil（打点安全跳过）。
func vmp4SourceStatFromCtx(ctx context.Context) *Vmp4SourceStat {
	if st, ok := ctx.Value(vmp4SourceKey{}).(*Vmp4SourceStat); ok {
		return st
	}
	return nil
}

// fetchSourceRange 回源上游取 [start,end] 字节（密文或明文），backupURL 依次重试。
// 返回数据与 Content-Range 对齐后的实际起始偏移；CDN 忽略 Range（200 且无 CR）时按前端策略报错，
// 避免样本整体错位。vmp4 按需解密与旧 MSE 兜底链路共用此回源原语。
func (s *Service) fetchSourceRange(ctx context.Context, entry *streamEntry, start, end int64) ([]byte, int64, error) {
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
			if parts := strings.SplitN(cr, "-", 2); len(parts) == 2 {
				if idx := strings.Index(parts[0], " "); idx >= 0 {
					if v, err := strconv.ParseInt(strings.TrimSpace(parts[0][idx+1:]), 10, 64); err == nil {
						actualStart = v
					}
				}
			}
		} else if res.StatusCode != http.StatusOK && start != 0 {
			lastErr = errors.New("CDN ignored Range request (200 without Content-Range)")
			continue
		}
		//s.logger.Printf("upstream range %d-%d -> HTTP %d, %dB, %s", start, end, res.StatusCode, len(body), time.Since(fetchStart).Round(time.Millisecond))
		return body, actualStart, nil
	}
	s.logger.Printf("upstream range %d-%d FAILED: %v (%s)", start, end, lastErr, time.Since(fetchStart).Round(time.Millisecond))
	return nil, 0, lastErr
}

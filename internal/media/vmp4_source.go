package media

import (
	"context"
	"fmt"
	"sync/atomic"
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

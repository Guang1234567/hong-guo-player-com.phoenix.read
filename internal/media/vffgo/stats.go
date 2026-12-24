package vffgo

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

// vffgoSourceStat 统计一次 vffgo 请求内各来源的样本数，供访问日志打印。
// 批量回源路径存在并发 goroutine，计数用原子整数无锁自增，不引入互斥锁。
type vffgoSourceStat struct {
	mem  atomic.Int64
	disk atomic.Int64
	cdn  atomic.Int64
}

func (st *vffgoSourceStat) add(src cacheSource) {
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
func (st *vffgoSourceStat) String() string {
	if st == nil {
		return "-"
	}
	return fmt.Sprintf("mem:%d disk:%d cdn:%d", st.mem.Load(), st.disk.Load(), st.cdn.Load())
}

type vffgoSourceKey struct{}

// WithVffgoSourceStat 在 ctx 上挂一个来源统计器，返回带统计器的 ctx 与该统计器；
// 未挂载时链路打点为静默空操作。
func WithVffgoSourceStat(ctx context.Context) (context.Context, *vffgoSourceStat) {
	st := &vffgoSourceStat{}
	return context.WithValue(ctx, vffgoSourceKey{}, st), st
}

// sourceStatFromCtx 取出 ctx 上的统计器；未挂载返回 nil（打点安全跳过）。
func sourceStatFromCtx(ctx context.Context) *vffgoSourceStat {
	if st, ok := ctx.Value(vffgoSourceKey{}).(*vffgoSourceStat); ok {
		return st
	}
	return nil
}

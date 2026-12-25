package vffgo

import (
	"fmt"
	"sync/atomic"
	"time"
)

// vffgoDiag 只读诊断计数器：只观测、不改变缓存行为。用于真机评估 chunkSize 选型
// （回填重叠浪费、淘汰是否精准、淘汰抖动）。计数为全局累积，跨请求不重置。
type vffgoDiag struct {
	putCalls     atomic.Int64 // 回填次数（PutCipher 调用次数）
	putBytesNew  atomic.Int64 // 回填新增覆盖字节
	putBytesOver atomic.Int64 // 回填与已有有效区间重叠字节（重复拉回、未新增覆盖）
	evictChunks  atomic.Int64 // LRU 淘汰 chunk 数
	evictBytes   atomic.Int64 // LRU 淘汰字节
	warmMiss     atomic.Int64 // 被近期淘汰 chunk 再次被请求（淘汰抖动）次数

	// recentEvicted 近期被淘汰 chunk 的键 → 淘汰时刻，由 cache.mu 保护；用于 warmMiss 判定。
	recentEvicted map[string]time.Time
}

// recentEvictTTL 被淘汰 chunk 在近期淘汰表内保留的时长，超时不再计 warmMiss。
const recentEvictTTL = 5 * time.Minute

func newVffgoDiag() *vffgoDiag {
	return &vffgoDiag{recentEvicted: map[string]time.Time{}}
}

func (d *vffgoDiag) evictKey(prefix string, idx int64) string {
	return fmt.Sprintf("%s|%d", prefix, idx)
}

// markEvicted 记录一个 chunk 被 LRU 淘汰；调用方须已持 cache 锁。
func (d *vffgoDiag) markEvicted(prefix string, idx int64, n int64) {
	d.evictChunks.Add(1)
	d.evictBytes.Add(n)
	d.recentEvicted[d.evictKey(prefix, idx)] = time.Now()
}

// forgetEvicted chunk 被重新回填时从近期淘汰表摘除；调用方须已持锁。
func (d *vffgoDiag) forgetEvicted(prefix string, idx int64) {
	delete(d.recentEvicted, d.evictKey(prefix, idx))
}

// clearEvicted 显式清空缓存时一并清空近期淘汰表；调用方须已持锁。
func (d *vffgoDiag) clearEvicted() {
	d.recentEvicted = map[string]time.Time{}
}

// snapshot 汇总当前诊断计数，输出单行可读字符串供访问日志打印。
func (d *vffgoDiag) snapshot() string {
	return fmt.Sprintf("put=%d new=%dB overlap=%dB evictChunks=%d evictBytes=%dB warmMiss=%d",
		d.putCalls.Load(), d.putBytesNew.Load(), d.putBytesOver.Load(),
		d.evictChunks.Load(), d.evictBytes.Load(), d.warmMiss.Load())
}

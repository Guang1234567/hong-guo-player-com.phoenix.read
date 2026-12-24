package vffgo

import (
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// vffgoDiag 只读诊断计数器：只观测、不改变缓存行为。用于真机评估 chunkSize 选型
// （一格跨几个样本、回填重叠浪费、淘汰是否精准）。计数为全局累积，跨请求不重置。
type vffgoDiag struct {
	collectHit   atomic.Int64 // 样本级内存命中数
	collectMiss atomic.Int64 // 样本级未命中数
	putCalls    atomic.Int64 // 整簇回填次数（PutCipher 调用次数）
	putBytesNew atomic.Int64 // 回填新增覆盖字节
	putBytesOver atomic.Int64 // 回填与已有有效区间重叠字节（重复拉回、未新增覆盖）
	evictChunks atomic.Int64 // LRU 淘汰 chunk 数
	evictBytes  atomic.Int64 // LRU 淘汰字节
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

// isWarmMiss 判定缺失 chunk 是否落在近期淘汰表内；命中则记一次 warmMiss。调用方须已持锁。
func (d *vffgoDiag) isWarmMiss(prefix string, idx int64) bool {
	k := d.evictKey(prefix, idx)
	t, ok := d.recentEvicted[k]
	if !ok {
		return false
	}
	if time.Since(t) > recentEvictTTL {
		delete(d.recentEvicted, k)
		return false
	}
	d.warmMiss.Add(1)
	return true
}

// forgetEvicted chunk 被重新回填或命中时从近期淘汰表摘除；调用方须已持锁。
func (d *vffgoDiag) forgetEvicted(prefix string, idx int64) {
	delete(d.recentEvicted, d.evictKey(prefix, idx))
}

// isFlowWarmMiss 整桶被回收（流桶已从 flows 删除）后回看：该流近期淘汰表内若仍有
// 未超时条目，视为整流 warmMiss，清表并返回 true。调用方须已持锁。
func (d *vffgoDiag) isFlowWarmMiss(prefix string) bool {
	kp := prefix + "|"
	warm := false
	now := time.Now()
	for k, t := range d.recentEvicted {
		if !strings.HasPrefix(k, kp) {
			continue
		}
		if now.Sub(t) > recentEvictTTL {
			delete(d.recentEvicted, k)
			continue
		}
		warm = true
		delete(d.recentEvicted, k)
	}
	return warm
}

// clearEvicted 显式清空缓存时一并清空近期淘汰表；调用方须已持锁。
func (d *vffgoDiag) clearEvicted() {
	d.recentEvicted = map[string]time.Time{}
}

// snapshot 汇总当前诊断计数，输出单行可读字符串供访问日志打印。
func (d *vffgoDiag) snapshot() string {
	hit := d.collectHit.Load()
	miss := d.collectMiss.Load()
	rate := 0.0
	if hit+miss > 0 {
		rate = float64(hit) / float64(hit+miss) * 100
	}
	return fmt.Sprintf("hit=%d miss=%d hitRate=%.1f%% put=%d new=%dB overlap=%dB evictChunks=%d evictBytes=%dB warmMiss=%d",
		hit, miss, rate,
		d.putCalls.Load(), d.putBytesNew.Load(), d.putBytesOver.Load(),
		d.evictChunks.Load(), d.evictBytes.Load(), d.warmMiss.Load())
}

// sampleSizeStat 单轨样本大小聚合。
type sampleSizeStat struct {
	n    int
	min  uint64
	max  uint64
	sum  uint64
}

func (s *sampleSizeStat) add(size uint64) {
	s.n++
	s.sum += size
	if s.n == 1 || size < s.min {
		s.min = size
	}
	if size > s.max {
		s.max = size
	}
}

func (s *sampleSizeStat) avg() uint64 {
	if s.n == 0 {
		return 0
	}
	return s.sum / uint64(s.n)
}

// layoutSampleDiag 汇总一集样本的大小、跨 chunk 边界占比与每 chunk 样本数分布，
// 用于评估固定 chunkSize 偏大还是偏小。纯元数据计算，不回源。
func layoutSampleDiag(vs []VirtualSample) string {
	var vid, aud sampleSizeStat
	cross := 0
	buckets := map[int64]int{} // chunk idx → 落在该段的样本数

	for i := range vs {
		s := &vs[i]
		st := &vid
		if s.Track == "audio" {
			st = &aud
		}
		st.add(uint64(s.Size))

		idxStart := int64(s.SrcOffset / vffgoChunkSize)
		idxEnd := int64((s.SrcOffset + uint64(s.Size) - 1) / vffgoChunkSize)
		if idxEnd > idxStart {
			cross++
		}
		for idx := idxStart; idx <= idxEnd; idx++ {
			buckets[idx]++
		}
	}

	counts := make([]int, 0, len(buckets))
	for _, n := range buckets {
		counts = append(counts, n)
	}
	sort.Ints(counts)
	bMin, bAvg, bMax := 0, 0, 0
	if n := len(counts); n > 0 {
		bMin = counts[0]
		bMax = counts[n-1]
		sum := 0
		for _, c := range counts {
			sum += c
		}
		bAvg = sum / n
	}

	crossRate := 0.0
	if len(vs) > 0 {
		crossRate = float64(cross) / float64(len(vs)) * 100
	}
	return fmt.Sprintf("samples=v%d/a%d videoSize[min/avg/max]=%d/%d/%dB audioSize[min/avg/max]=%d/%d/%dB crossChunk=%d(%.1f%%) chunks=%d samplesPerChunk[min/avg/max]=%d/%d/%d",
		vid.n, aud.n, vid.min, vid.avg(), vid.max, aud.min, aud.avg(), aud.max,
		cross, crossRate, len(buckets), bMin, bAvg, bMax)
}

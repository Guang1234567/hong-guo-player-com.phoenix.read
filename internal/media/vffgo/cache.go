package vffgo

import (
	"container/list"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

// 段包二级内存缓存（纯内存，磁盘 .bin 骨架已停用）。
//
// 组织分两层：
//   - 外层 LRU 按流身份分桶，键 = series/episode/definition/codec/keyHex/track，
//     避免同集多清晰度 / 不同密钥的样本串缓存。
//   - 内层 LRU 按样本编号段组织，段键 = sampleIdx / vffgoSegSamples；
//     段内 vffgoSegSamples 个独立槽位，各存一份明文样本，样本不可跨段。
//
// 段是批量收集与 LRU 淘汰的最小单元：命中段一次性收集段内所需样本，
// 淘汰时整段回收。缓存的是解密后明文，命中路径不再走 AES 解密。

const (
	// vffgoSegSamples 每个编号段容纳的样本槽位数。
	vffgoSegSamples = 256
	// vffgoMemMaxBytes 内存软上限；一集明文样本通常数 MB，这里预留多集余量。
	vffgoMemMaxBytes = 256 << 20
	// vffgoMemWatermark 内存超上限后淘汰到该比例。
	vffgoMemWatermark = 80
)

// vffgoSegment 一个样本编号段：定长槽位独立存放明文样本。
type vffgoSegment struct {
	idx   int64
	slots [vffgoSegSamples]*[]byte
	bytes int64 // 段内明文字节总量
	count int   // 已回填样本数
	elem  *list.Element
}

// vffgoFlow 一条流的一轨：外层桶，内层挂该流的编号段 LRU。
type vffgoFlow struct {
	key       string
	segs      map[int64]*vffgoSegment
	inner     *list.List
	usedBytes int64
	elem      *list.Element
}

type vffgoCache struct {
	root    string // 磁盘根目录预留（磁盘缓存已停用）
	memMax  int64
	diskMax int64

	mu        sync.Mutex
	flows     map[string]*vffgoFlow
	outer     *list.List
	usedBytes int64
}

func newVffgoCache(root string, diskMaxBytes int64) *vffgoCache {
	memMax := int64(vffgoMemMaxBytes)
	if diskMaxBytes > 0 && diskMaxBytes < memMax {
		memMax = diskMaxBytes
	}
	return &vffgoCache{
		root:    root,
		memMax:  memMax,
		diskMax: diskMaxBytes,
		flows:   make(map[string]*vffgoFlow),
		outer:   list.New(),
	}
}

// vffgoSafeID 去除路径分隔与目录穿越字符，保证 id 只作为单级键片段。
func vffgoSafeID(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', '.', ':':
			return '_'
		}
		return r
	}, s)
	if s == "" || s == "_" {
		return "unknown"
	}
	return filepath.Base(s)
}

// flowPrefix 流身份前缀：series/episode/definition/codec/keyHex 五段不变身份清洗拼接。
// 一批样本共享同一前缀，只在入口算一次；轨段由 flowKey 追加，避免逐样本重复清洗五段。
func flowPrefix(src Source) string {
	return fmt.Sprintf("%s/%s/%s/%s/%s",
		vffgoSafeID(src.SeriesID),
		vffgoSafeID(src.EpisodeID),
		vffgoSafeID(src.Definition),
		vffgoSafeID(src.Codec),
		vffgoSafeID(src.KeyHex),
	)
}

// flowKey 在前缀后追加轨段，得到外层流桶完整键。
func flowKey(prefix, track string) string {
	return prefix + "/" + vffgoSafeID(track)
}

// Collect 批量取一批样本明文。prefix 为该批共享的流身份前缀（见 flowPrefix）。
// 返回与 vs 等长的 plain 与命中来源：命中槽位 plain 为明文、hits 为 srcMem；未命中 plain 为 nil、hits 为 srcMiss。
func (c *vffgoCache) Collect(prefix string, vs []VirtualSample) (plain [][]byte, hits []cacheSource) {
	plain = make([][]byte, len(vs))
	hits = make([]cacheSource, len(vs))

	c.mu.Lock()
	defer c.mu.Unlock()

	// 句柄复用对齐 PutBatch：连续同轨复用流桶，连续同段复用段句柄；换轨清空段句柄，
	// 段不能跨轨共享。flow 即使为 nil 也缓存，避免同轨连续样本重复查 flows map。
	var lastTrack string
	var lastFlow *vffgoFlow
	var lastSegIdx int64 = -1
	var lastSeg *vffgoSegment
	for i := range vs {
		track := vs[i].Track
		if track != lastTrack {
			lastFlow = c.flows[flowKey(prefix, track)]
			lastTrack = track
			lastSeg, lastSegIdx = nil, -1
		}
		flow := lastFlow
		if flow == nil {
			hits[i] = srcMiss
			continue
		}
		segIdx := int64(vs[i].SampleIdx / vffgoSegSamples)
		if segIdx != lastSegIdx {
			lastSeg = flow.segs[segIdx]
			lastSegIdx = segIdx
		}
		seg := lastSeg
		if seg == nil {
			hits[i] = srcMiss
			continue
		}
		p := seg.slots[vs[i].SampleIdx%vffgoSegSamples]
		if p == nil {
			hits[i] = srcMiss
			continue
		}
		plain[i] = *p
		hits[i] = srcMem
		c.touchFlowLocked(flow)
		c.touchSegLocked(flow, seg)
	}
	return
}

// Put 回填一个样本明文到所属段槽位；覆盖旧样本时先扣减旧字节。prefix 为流身份前缀。
func (c *vffgoCache) Put(prefix string, vs VirtualSample, plainData []byte) {
	if len(plainData) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	flow := c.flowFor(prefix, vs.Track)
	seg := c.segFor(flow, vs.SampleIdx)
	c.putSlot(flow, seg, vs, plainData)
}

// PutBatch 批量回填一簇已解密样本：流句柄按 Track 复用、段句柄按段复用，
// 避免逐样本重复查 flows / segs 与重复拼流身份键。簇内样本可能混轨（音视频按偏移交错），
// 换轨必须重取流桶。解密须在锁外完成。
func (c *vffgoCache) PutBatch(prefix string, items []VirtualSample, plains [][]byte) {
	if len(items) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	var lastTrack string
	var lastFlow *vffgoFlow
	var lastSegIdx int64 = -1
	var lastSeg *vffgoSegment
	for i := range items {
		if len(plains[i]) == 0 {
			continue
		}
		track := items[i].Track
		if lastFlow == nil || track != lastTrack {
			lastFlow = c.flowFor(prefix, track)
			lastTrack = track
			lastSeg, lastSegIdx = nil, -1
		}
		segIdx := int64(items[i].SampleIdx / vffgoSegSamples)
		if lastSeg == nil || segIdx != lastSegIdx {
			lastSeg = c.segFor(lastFlow, items[i].SampleIdx)
			lastSegIdx = segIdx
		}
		c.putSlot(lastFlow, lastSeg, items[i], plains[i])
	}
}

// flowFor 取或建外层流桶（调用方须已持锁）。prefix 为流身份前缀。
func (c *vffgoCache) flowFor(prefix string, track string) *vffgoFlow {
	key := flowKey(prefix, track)
	flow := c.flows[key]
	if flow == nil {
		flow = &vffgoFlow{key: key, segs: make(map[int64]*vffgoSegment), inner: list.New()}
		c.flows[key] = flow
		flow.elem = c.outer.PushFront(flow)
	}
	return flow
}

// segFor 取或建流内编号段（调用方须已持锁）。
func (c *vffgoCache) segFor(flow *vffgoFlow, sampleIdx int) *vffgoSegment {
	segIdx := int64(sampleIdx / vffgoSegSamples)
	seg := flow.segs[segIdx]
	if seg == nil {
		seg = &vffgoSegment{idx: segIdx}
		flow.segs[segIdx] = seg
		seg.elem = flow.inner.PushFront(seg)
	}
	return seg
}

// putSlot 把明文写入给定流/段槽位，复用句柄、不再查表；覆盖旧样本先扣减旧字节（调用方须已持锁）。
func (c *vffgoCache) putSlot(flow *vffgoFlow, seg *vffgoSegment, vs VirtualSample, plainData []byte) {
	slot := vs.SampleIdx % vffgoSegSamples
	if old := seg.slots[slot]; old != nil {
		size := int64(len(*old))
		seg.bytes -= size
		flow.usedBytes -= size
		c.usedBytes -= size
	} else {
		seg.count++
	}

	cp := make([]byte, len(plainData))
	copy(cp, plainData)
	seg.slots[slot] = &cp
	size := int64(len(cp))
	seg.bytes += size
	flow.usedBytes += size
	c.usedBytes += size

	c.touchFlowLocked(flow)
	c.touchSegLocked(flow, seg)
	c.evictLocked()
}

func (c *vffgoCache) touchFlowLocked(flow *vffgoFlow) {
	if head := c.outer.Front(); head == nil || head.Value == flow {
		return
	}
	c.outer.MoveToFront(flow.elem)
}

func (c *vffgoCache) touchSegLocked(flow *vffgoFlow, seg *vffgoSegment) {
	if head := flow.inner.Front(); head == nil || head.Value == seg {
		return
	}
	flow.inner.MoveToFront(seg.elem)
}

// evictLocked 超内存上限时按 LRU 整段淘汰：先剔最久未用流的最旧段，回落至水位线。
func (c *vffgoCache) evictLocked() {
	limit := c.memMax * vffgoMemWatermark / 100
	for c.usedBytes > c.memMax && c.outer.Len() > 0 {
		flow := c.outer.Back().Value.(*vffgoFlow)

		var seg *vffgoSegment
		if flow.inner.Len() > 0 {
			seg = flow.inner.Back().Value.(*vffgoSegment)
		}
		if seg == nil {
			// 空流桶直接摘除。
			c.outer.Remove(flow.elem)
			delete(c.flows, flow.key)
			continue
		}

		c.removeSegLocked(flow, seg)
		if flow.inner.Len() == 0 {
			c.outer.Remove(flow.elem)
			delete(c.flows, flow.key)
		}
		if c.usedBytes <= limit {
			break
		}
	}
}

func (c *vffgoCache) removeSegLocked(flow *vffgoFlow, seg *vffgoSegment) {
	delete(flow.segs, seg.idx)
	flow.inner.Remove(seg.elem)
	for _, p := range seg.slots {
		if p != nil {
			size := int64(len(*p))
			seg.bytes -= size
			flow.usedBytes -= size
			c.usedBytes -= size
		}
	}
}

// Clear 清空全部内存缓存。
func (c *vffgoCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flows = make(map[string]*vffgoFlow)
	c.outer = list.New()
	c.usedBytes = 0
}

// evictDisk 磁盘缓存已停用；保留空实现兼容 Manager.EvictDisk 调用。
func (c *vffgoCache) evictDisk() {}

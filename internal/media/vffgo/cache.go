package vffgo

import (
	"container/list"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

// 密文字节 chunk 二级内存缓存（纯内存，磁盘 .bin 骨架已停用）。
//
// 组织分两层：
//   - 外层 LRU 按流身份分桶，键 = series/episode/definition/codec/keyHex，
//     避免同集多清晰度 / 不同密钥的密文串缓存。不分 track：样本按上游全局
//     SrcOffset 寻址，音视频偏移天然不撞号。
//   - 内层 LRU 按固定字节段组织，chunk 键 = SrcOffset / vffgoChunkSize；
//     entry 存该区间内已回源到的上游密文（未解密），lo/hi 记录 chunk 内
//     有效字节区间，支持部分回填与交叠合并。
//
// 缓存的是密文原始字节：命中路径仍须逐样本解密（IV/Subs 样本级），本层只省
// 回源 Range。chunk 是固定字节边界，样本为变长字节区间，跨 chunk 样本由
// 读取侧拼连续密文缓冲。

const (
	// vffgoChunkSize 固定字节段大小。
	vffgoChunkSize = 32 << 10 // 32 KiB
	// vffgoMemMaxBytes 内存软上限；真机单集回填约 4 MB，32 MiB 约驻留 7~8 集，
	// 超线后按外层流 LRU + 内层 chunk LRU 淘汰。
	vffgoMemMaxBytes = 32 << 20
	// vffgoMemWatermark 内存超上限后淘汰到该比例。
	vffgoMemWatermark = 80
)

// vffgoChunk 一个固定字节段：存该区间内已回源到的上游密文。
type vffgoChunk struct {
	idx   int64  // SrcOffset / chunkSize
	lo, hi int    // chunk 内有效字节区间 [lo, hi)（包络边界，内部可能仍有空洞）
	data  []byte // 原始上游密文（未解密）
	bits  []byte // chunk 内已回填字节位图（1=该字节已有有效密文），区分包络内部空洞
	bytes int64
	elem  *list.Element
}

// setChunkBits 置位 chunk 内 [lo, hi) 已回填。
func setChunkBits(bits []byte, lo, hi int) {
	for p := lo; p < hi; p++ {
		bits[p>>3] |= 1 << (p & 7)
	}
}

// chunkBitsSet 判断 chunk 内 [lo, hi) 字节是否全部已回填（无空洞）。
func chunkBitsSet(bits []byte, lo, hi int) bool {
	for p := lo; p < hi; p++ {
		if bits[p>>3]&(1<<(p&7)) == 0 {
			return false
		}
	}
	return true
}

// vffgoFlow 一条流的外层桶：内层挂该流的 chunk LRU。
type vffgoFlow struct {
	key       string
	chunks    map[int64]*vffgoChunk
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
	diag      *vffgoDiag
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
		diag:    newVffgoDiag(),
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
// 一批样本共享同一前缀，只在入口算一次。
func flowPrefix(src Source) string {
	return fmt.Sprintf("%s/%s/%s/%s/%s",
		vffgoSafeID(src.SeriesID),
		vffgoSafeID(src.EpisodeID),
		vffgoSafeID(src.Definition),
		vffgoSafeID(src.Codec),
		vffgoSafeID(src.KeyHex),
	)
}

// CollectCipher 判定 vs 各样本的密文是否已被 chunk 完整覆盖。
// 全覆盖：返回拼接好的连续密文，hits=srcMem；任一 chunk 缺口：整样本记 srcMiss，
// ciphers[i]=nil。样本级整样本命中，不做部分命中。
func (c *vffgoCache) CollectCipher(prefix string, vs []VirtualSample) (ciphers [][]byte, hits []cacheSource) {
	ciphers = make([][]byte, len(vs))
	hits = make([]cacheSource, len(vs))

	c.mu.Lock()
	defer c.mu.Unlock()

	flow := c.flows[prefix]
	if flow == nil {
		warm := c.diag.isFlowWarmMiss(prefix)
		for i := range vs {
			hits[i] = srcMiss
			if warm {
				c.diag.warmMiss.Add(1)
			}
		}
		c.diag.collectMiss.Add(int64(len(vs)))
		return
	}

	for i := range vs {
		off := vs[i].SrcOffset
		size := uint64(vs[i].Size)
		if size == 0 {
			hits[i] = srcMiss
			c.diag.collectMiss.Add(1)
			continue
		}
		idxStart := int64(off / vffgoChunkSize)
		idxEnd := int64((off + size - 1) / vffgoChunkSize)

		// 先只做覆盖判定，缺口即整样本 miss，不预分配缓冲。
		covered := true
		for idx := idxStart; idx <= idxEnd; idx++ {
			chunkStart := uint64(idx) * vffgoChunkSize
			ch := flow.chunks[idx]
			if ch == nil {
				c.diag.isWarmMiss(prefix, idx)
				covered = false
				break
			}
			sLo := max(off, chunkStart)
			sHi := min(off+size, chunkStart+vffgoChunkSize)
			relLo, relHi := int(sLo-chunkStart), int(sHi-chunkStart)
			if relLo < ch.lo || relHi > ch.hi || !chunkBitsSet(ch.bits, relLo, relHi) {
				c.diag.isWarmMiss(prefix, idx)
				covered = false
				break
			}
		}
		if !covered {
			hits[i] = srcMiss
			c.diag.collectMiss.Add(1)
			continue
		}

		// 全覆盖：跨 chunk 拼出连续密文缓冲。
		cipher := make([]byte, size)
		pos := off
		for idx := idxStart; idx <= idxEnd; idx++ {
			chunkStart := uint64(idx) * vffgoChunkSize
			ch := flow.chunks[idx]
			sLo := max(off, chunkStart)
			sHi := min(off+size, chunkStart+vffgoChunkSize)
			relLo := int(sLo - chunkStart)
			n := sHi - sLo
			srcOff := relLo - ch.lo
			copy(cipher[pos-off:pos-off+n], ch.data[srcOff:srcOff+int(n)])
			pos += n
			c.diag.forgetEvicted(prefix, idx)
			c.touchChunkLocked(flow, ch)
		}
		ciphers[i] = cipher
		hits[i] = srcMem
		c.diag.collectHit.Add(1)
		c.touchFlowLocked(flow)
	}
	return
}

// PutCipher 把一段从 base 起的上游密文按 chunk 落槽。已有 chunk 分三情形：
// 全覆盖保留旧字节仅刷新 LRU；交叠/相邻合并 lo/hi；不相交以最新回填替换。
// 解密须在锁外完成；本方法只落密文。
func (c *vffgoCache) PutCipher(prefix string, base int64, raw []byte) {
	if len(raw) == 0 || base < 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	flow := c.flowFor(prefix)
	c.diag.putCalls.Add(1)
	pos := base
	rem := raw
	cs := int64(vffgoChunkSize)
	for len(rem) > 0 {
		idx := int64(pos / cs)
		lo := int(pos % cs)
		take := min(int(cs)-lo, len(rem))
		hi := lo + take
		slice := rem[:take]

		ch := flow.chunks[idx]
		var overlap int
		if ch == nil {
			cp := make([]byte, take)
			copy(cp, slice)
			bits := make([]byte, vffgoChunkSize/8)
			setChunkBits(bits, lo, hi)
			ch = &vffgoChunk{idx: idx, lo: lo, hi: hi, data: cp, bits: bits, bytes: int64(take)}
			flow.chunks[idx] = ch
			ch.elem = flow.inner.PushFront(ch)
			flow.usedBytes += int64(take)
			c.usedBytes += int64(take)
		} else {
			if ovLo, ovHi := max(lo, ch.lo), min(hi, ch.hi); ovHi > ovLo {
				overlap = ovHi - ovLo
			}
			switch {
			case lo >= ch.lo && hi <= ch.hi:
				// 已全覆盖：保留旧字节，仅刷新 LRU。
			default:
				// 交叠或同 chunk 内不相交：扩展缓冲，旧段原样保留、新段写入，
				// 区间空洞留零；不相交也不覆盖同 chunk 的其他已回填样本。
				newLo := min(lo, ch.lo)
				newHi := max(hi, ch.hi)
				merged := make([]byte, newHi-newLo)
				copy(merged[ch.lo-newLo:], ch.data)
				copy(merged[lo-newLo:], slice)
				// 位图按 chunk 内绝对偏移 OR：先保留旧有效位，再置上新段位。
				mbits := make([]byte, vffgoChunkSize/8)
				for p := ch.lo; p < ch.hi; p++ {
					if ch.bits[p>>3]&(1<<(p&7)) != 0 {
						mbits[p>>3] |= 1 << (p & 7)
					}
				}
				setChunkBits(mbits, lo, hi)
				delta := int64(len(merged) - len(ch.data))
				ch.lo, ch.hi, ch.data, ch.bits = newLo, newHi, merged, mbits
				ch.bytes = int64(len(merged))
				flow.usedBytes += delta
				c.usedBytes += delta
			}
			c.touchChunkLocked(flow, ch)
		}
		c.diag.putBytesOver.Add(int64(overlap))
		c.diag.putBytesNew.Add(int64(take - overlap))
		c.diag.forgetEvicted(prefix, idx)
		c.touchFlowLocked(flow)
		c.evictLocked()

		pos += int64(take)
		rem = rem[take:]
	}
}

// flowFor 取或建外层流桶（调用方须已持锁）。
func (c *vffgoCache) flowFor(prefix string) *vffgoFlow {
	flow := c.flows[prefix]
	if flow == nil {
		flow = &vffgoFlow{key: prefix, chunks: make(map[int64]*vffgoChunk), inner: list.New()}
		c.flows[prefix] = flow
		flow.elem = c.outer.PushFront(flow)
	}
	return flow
}

func (c *vffgoCache) touchFlowLocked(flow *vffgoFlow) {
	if head := c.outer.Front(); head == nil || head.Value == flow {
		return
	}
	c.outer.MoveToFront(flow.elem)
}

func (c *vffgoCache) touchChunkLocked(flow *vffgoFlow, ch *vffgoChunk) {
	if head := flow.inner.Front(); head == nil || head.Value == ch {
		return
	}
	flow.inner.MoveToFront(ch.elem)
}

// evictLocked 超内存上限时按 LRU 整 chunk 淘汰：先剔最久未用流的最旧 chunk，回落至水位线。
func (c *vffgoCache) evictLocked() {
	limit := c.memMax * vffgoMemWatermark / 100
	for c.usedBytes > c.memMax && c.outer.Len() > 0 {
		flow := c.outer.Back().Value.(*vffgoFlow)

		var ch *vffgoChunk
		if flow.inner.Len() > 0 {
			ch = flow.inner.Back().Value.(*vffgoChunk)
		}
		if ch == nil {
			// 空流桶直接摘除。
			c.outer.Remove(flow.elem)
			delete(c.flows, flow.key)
			continue
		}

		c.diag.markEvicted(flow.key, ch.idx, ch.bytes)
		c.removeChunkLocked(flow, ch)
		if flow.inner.Len() == 0 {
			c.outer.Remove(flow.elem)
			delete(c.flows, flow.key)
		}
		if c.usedBytes <= limit {
			break
		}
	}
}

func (c *vffgoCache) removeChunkLocked(flow *vffgoFlow, ch *vffgoChunk) {
	delete(flow.chunks, ch.idx)
	flow.inner.Remove(ch.elem)
	flow.usedBytes -= ch.bytes
	c.usedBytes -= ch.bytes
}

// diagSnapshot 汇总诊断计数 + 当前驻留字节与流桶数（诊断用，锁保护）。
func (c *vffgoCache) diagSnapshot() string {
	c.mu.Lock()
	used, flows := c.usedBytes, len(c.flows)
	c.mu.Unlock()
	return fmt.Sprintf("%s used=%dB flows=%d", c.diag.snapshot(), used, flows)
}

// Clear 清空全部内存缓存。
func (c *vffgoCache) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flows = make(map[string]*vffgoFlow)
	c.outer = list.New()
	c.usedBytes = 0
	c.diag.clearEvicted()
}

// evictDisk 磁盘缓存已停用；保留空实现兼容 Manager.EvictDisk 调用。
func (c *vffgoCache) evictDisk() {}

package vffgo

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
)

// 密文字节 chunk 二级内存缓存（纯内存，磁盘 .bin 骨架已停用）。
//
// 组织分两层：
//   - 外层 LRU 按流身份分桶，键 = series/episode/definition/codec/keyHex + URL 内容指纹，
//     避免同集多清晰度 / 不同密钥 / 备用线路的密文串缓存。不分 track：样本按上游全局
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
	// vffgoMaxReadSpan 单次 readPrefix 加锁拷贝的字节上限。
	vffgoMaxReadSpan = 1 << 20
	// vffgoHoleScanMax nextHoleEnd 向后扫描的 chunk 数上限。
	vffgoHoleScanMax = 64
)

// vffgoChunk 一个固定字节段：存该区间内已回源到的上游密文。
// lo/hi 为 chunk 内有效包络 [lo, hi)；data 以 lo 为基准、长度 hi-lo。包络内部不另存空洞位，
// 读取侧 readPrefix 遇 chunk 缺失或包络断点即停，洞按 miss 处理。
type vffgoChunk struct {
	idx    int64  // SrcOffset / chunkSize
	lo, hi int    // chunk 内有效字节区间 [lo, hi)
	data   []byte // 原始上游密文（未解密）
	bytes  int64
	elem   *list.Element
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

// flowPrefix 流身份前缀：series/episode/definition/codec/keyHex 五段不变身份清洗拼接，
// 末尾再附 URL/备用线/独立音轨/keyHex 的内容指纹短段（#333），消解同集多流、备用线路
// 或 meta 错填导致的跨流串缓存明文。一批样本共享同一前缀，只在入口算一次。
func flowPrefix(src Source) string {
	return fmt.Sprintf("%s/%s/%s/%s/%s/%s",
		vffgoSafeID(src.SeriesID),
		vffgoSafeID(src.EpisodeID),
		vffgoSafeID(src.Definition),
		vffgoSafeID(src.Codec),
		vffgoSafeID(src.KeyHex),
		urlFingerprint(src),
	)
}

// urlFingerprint 对回源地址族（主 URL / 备用线 / 独立音轨）与密钥做 SHA-256 短摘要，
// 取前 8 字节十六进制（16 hex）作为内容指纹。URL 会随签名轮换，不进明文段，只进指纹兜底区分。
func urlFingerprint(src Source) string {
	h := sha256.New()
	h.Write([]byte(src.URL))
	h.Write([]byte{0})
	h.Write([]byte(src.BackupURL))
	h.Write([]byte{0})
	h.Write([]byte(src.AudioURL))
	h.Write([]byte{0})
	h.Write([]byte(src.KeyHex))
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// hasAt 单点判定 offset 是否已缓存（数据面 hybrid 回源前探测起点用）。
func (c *vffgoCache) hasAt(prefix string, offset int64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	flow := c.flows[prefix]
	if flow == nil {
		return false
	}
	cs := int64(vffgoChunkSize)
	ch := flow.chunks[offset/cs]
	if ch == nil {
		return false
	}
	rel := int(offset % cs)
	return rel >= ch.lo && rel < ch.hi
}

// readPrefix 从 offset 起返回最长连续已缓存前缀的拷贝，最多 maxLen（封顶 vffgoMaxReadSpan）。
// 跨 chunk 连续拼接；遇 chunk 缺失、包络断点或 chunk 尾即停，洞字节不回填补零。
func (c *vffgoCache) readPrefix(prefix string, offset, maxLen int64) []byte {
	if offset < 0 || maxLen <= 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	flow := c.flows[prefix]
	if flow == nil {
		return nil
	}
	want := min(maxLen, vffgoMaxReadSpan)
	cs := int64(vffgoChunkSize)
	pos := offset
	var out []byte
	for want > 0 {
		idx := pos / cs
		rel := int(pos % cs)
		ch := flow.chunks[idx]
		if ch == nil || rel < ch.lo || rel >= ch.hi {
			break
		}
		c.touchChunkLocked(flow, ch)
		avail := min(int64(ch.hi-rel), want)
		startInData := rel - ch.lo
		out = append(out, ch.data[startInData:startInData+int(avail)]...)
		pos += avail
		want -= avail
		if rel+int(avail) < int(cs) {
			break
		}
	}
	return out
}

// nextHoleEnd 返回从 pos 起的未缓存洞在 end 内的 inclusive 结束偏移；
// 若后面某已缓存 chunk 起点落在 (pos, end] 内，洞止于其前，避免重复回源；最多扫 vffgoHoleScanMax 个 chunk。
func (c *vffgoCache) nextHoleEnd(prefix string, pos, end int64) int64 {
	if pos > end {
		return end
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	flow := c.flows[prefix]
	if flow == nil {
		return end
	}
	cs := int64(vffgoChunkSize)
	startIdx := pos / cs
	endIdx := min(end/cs, startIdx+vffgoHoleScanMax)
	for idx := startIdx; idx <= endIdx; idx++ {
		ch := flow.chunks[idx]
		if ch == nil {
			continue
		}
		entryStart := idx*cs + int64(ch.lo)
		if entryStart > pos && entryStart <= end {
			return entryStart - 1
		}
	}
	return end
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
			ch = &vffgoChunk{idx: idx, lo: lo, hi: hi, data: cp, bytes: int64(take)}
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
			case lo <= ch.hi && hi >= ch.lo:
				// 交叠/相邻：合并为一个 span，旧段原样保留、新段写入。
				newLo := min(lo, ch.lo)
				newHi := max(hi, ch.hi)
				merged := make([]byte, newHi-newLo)
				copy(merged[ch.lo-newLo:], ch.data)
				copy(merged[lo-newLo:], slice)
				delta := int64(len(merged) - len(ch.data))
				ch.lo, ch.hi, ch.data, ch.bytes = newLo, newHi, merged, int64(len(merged))
				flow.usedBytes += delta
				c.usedBytes += delta
			default:
				// 同 chunk 不相交：以最新回填替换旧段。
				cp := make([]byte, take)
				copy(cp, slice)
				delta := int64(len(cp) - len(ch.data))
				ch.lo, ch.hi, ch.data, ch.bytes = lo, hi, cp, int64(take)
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

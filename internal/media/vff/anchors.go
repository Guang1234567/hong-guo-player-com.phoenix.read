package vff

import (
	"sort"
	"sync"
)

// anchor 一条关键帧锚点：把对外输出流的字节水位，映射到该关键帧在输入源的定位信息。
//
// 方案 B 对照表：浏览器发来 Range 字节 L（输出流体系）时，查表得到不晚于 L 的最近
// 关键帧。mov demuxer + http 不支持按字节 seek（AVSEEK_FLAG_BYTE 返回 EINVAL），
// 因此定位走时间戳：ptsUs 为该关键帧换算到 AV_TIME_BASE（微秒）的展示时间，
// 供 SeekSeconds 定位；srcPos 保留作调试与未来 BYTE seek 用途。库不提供输出↔输入
// 布局的反向换算，这张表正是用来跨过该映射。
type anchor struct {
	outOffset int64 // 锚点包在输出流中的累计字节水位（近似：库分片刷出可能滞后于喂入时刻）
	srcPos    int64 // 包在输入源文件的字节偏移（AVPacket.pos）；<0 表示不可用，不入表
	ptsUs     int64 // 关键帧展示时间换算到微秒（AV_TIME_BASE）；<0 表示时间戳缺失
	streamIdx int   // 所属流下标
}

// anchorTable 稀疏关键帧锚点表，按 outOffset 升序；作用域为一条播放会话（一集）。
// 表在 remux 过程中顺序累积，lookup 用二分查找。
type anchorTable struct {
	mu      sync.Mutex
	entries []anchor
}

func newAnchorTable() *anchorTable { return &anchorTable{} }

// record 追加一条锚点。remux 按播放顺序喂入，outOffset 天然升序；srcPos<0（源位置
// 未知）的包不入表。表为 nil 时静默忽略，便于未挂对照表的通路（如探针/测试）使用。
func (t *anchorTable) record(a anchor) {
	if t == nil || a.srcPos < 0 {
		return
	}
	t.mu.Lock()
	t.entries = append(t.entries, a)
	t.mu.Unlock()
}

// lookupEntry 返回不晚于 outOffset 的最后一条锚点；没有可用锚点返回 ok=false。
func (t *anchorTable) lookupEntry(outOffset int64) (anchor, bool) {
	if t == nil {
		return anchor{}, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(t.entries)
	if n == 0 {
		return anchor{}, false
	}
	// 第一个 outOffset > target 的位置；其前一条即不晚于 target 的最近锚点。
	i := sort.Search(n, func(i int) bool { return t.entries[i].outOffset > outOffset })
	if i == 0 {
		return anchor{}, false
	}
	return t.entries[i-1], true
}

// lookup 返回不晚于 outOffset 的最后一条锚点源偏移；没有可用锚点返回 -1。
func (t *anchorTable) lookup(outOffset int64) int64 {
	a, ok := t.lookupEntry(outOffset)
	if !ok {
		return -1
	}
	return a.srcPos
}

// len 返回已记录的锚点数（调试/日志用）。
func (t *anchorTable) len() int {
	if t == nil {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

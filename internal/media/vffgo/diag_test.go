package vffgo

import (
	"bytes"
	"testing"
)

// 回填重叠字节与新增字节应被正确拆分：全新段全部记 new，二次全覆盖记 over。
func TestZZVffgoDiagBackfillOverlap(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "k"))

	c.PutCipher(prefix, 100, make([]byte, 140)) // 全新：140B 全为新增
	c.PutCipher(prefix, 100, make([]byte, 40))  // 已全覆盖：40B 全为重叠

	if got := c.diag.putBytesNew.Load(); got != 140 {
		t.Errorf("new bytes=%d want 140", got)
	}
	if got := c.diag.putBytesOver.Load(); got != 40 {
		t.Errorf("overlap bytes=%d want 40", got)
	}
}

// LRU 淘汰掉的 chunk 再次被请求应记 warmMiss（淘汰抖动）。
func TestZZVffgoDiagWarmMiss(t *testing.T) {
	// 上限 100B、水位 80B；四段各 30B 共 120B，回填第四段时淘汰最旧 chunk。
	c := newVffgoCache(t.TempDir(), 100)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "k"))
	for _, off := range []uint64{0, 40000, 80000, 120000} {
		c.PutCipher(prefix, int64(off), bytes.Repeat([]byte("a"), 30))
	}
	if c.diag.evictChunks.Load() == 0 {
		t.Fatal("expected at least one chunk evicted")
	}

	_, hits := c.CollectCipher(prefix, []VirtualSample{testSample("video", 0, 0, 30)})
	if hits[0] == srcMem {
		t.Error("oldest evicted chunk should miss")
	}
	if c.diag.warmMiss.Load() == 0 {
		t.Error("warmMiss not counted after eviction")
	}
}

package vmp4

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestZZVmp4CacheMemHit(t *testing.T) {
	dir := t.TempDir()
	c := newVmp4Cache(dir, 1<<20)
	payload := []byte("sample-payload-001")
	c.Put("s1", "e1", "video", 0, payload)

	first, ok := c.Peek("s1", "e1", "video", 0)
	if !ok {
		t.Fatal("memory miss after Put")
	}
	if !bytes.Equal(first, payload) {
		t.Fatalf("first=%q", first)
	}
	// 再次查询仍应命中内存。
	second, ok := c.Peek("s1", "e1", "video", 0)
	if !ok {
		t.Fatal("second memory miss")
	}
	if !bytes.Equal(second, payload) {
		t.Errorf("second=%q", second)
	}
}

func TestZZVmp4CacheDiskReadback(t *testing.T) {
	// 磁盘缓存已停用（cache.go 中 peekSource/Put 的磁盘分支已注释），本回读用例跳过；
	// 断言代码保留以便恢复磁盘缓存时直接启用。
	t.Skip("disk cache disabled; memory-only LRU in effect")

	dir := t.TempDir()

	c1 := newVmp4Cache(dir, 1<<20)
	payload := []byte("persisted-sample")
	c1.Put("series-9", "episode-77", "audio", 3, payload)

	// 新实例（空内存）共享同一磁盘根，应从磁盘回读。
	c2 := newVmp4Cache(dir, 1<<20)
	data, ok := c2.Peek("series-9", "episode-77", "audio", 3)
	if !ok {
		t.Fatal("disk readback miss")
	}
	if !bytes.Equal(data, payload) {
		t.Errorf("disk readback=%q", data)
	}

	// 磁盘文件路径符合 series/episode 布局。
	p := c2.diskPath("series-9", "episode-77", "audio", 3)
	want := filepath.Join("series-9", "episode-77", "audio-3.bin")
	if !stringsHasSuffix(p, want) {
		t.Errorf("disk path=%q want suffix %q", p, want)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("disk file missing: %v", err)
	}
}

func TestZZVmp4CacheLRU(t *testing.T) {
	dir := t.TempDir()
	// 内存上限 100 字节，每条 30 字节，放入 5 条后最早的应被淘汰。
	c := newVmp4Cache(dir, 100)

	for i := 0; i < 5; i++ {
		c.Put("s", "e", "video", i, bytes.Repeat([]byte("a"), 30))
	}

	c.mu.Lock()
	_, oldestOk := c.mem["s/e/video/0"]
	_, newestOk := c.mem["s/e/video/4"]
	c.mu.Unlock()

	if oldestOk {
		t.Error("oldest entry should have been evicted by LRU")
	}
	if !newestOk {
		t.Error("newest entry should still be cached")
	}
}

func TestZZVmp4SafeID(t *testing.T) {
	cases := map[string]string{
		"7660507391078714430": "7660507391078714430",
		"../etc":              "___etc",
		"a/b\\c":              "a_b_c",
		"":                    "unknown",
	}
	for in, want := range cases {
		if got := vmp4SafeID(in); got != want {
			t.Errorf("vmp4SafeID(%q)=%q want %q", in, got, want)
		}
	}
}

func stringsHasSuffix(s, suffix string) bool {
	return len(s) >= len(suffix) && s[len(s)-len(suffix):] == suffix
}

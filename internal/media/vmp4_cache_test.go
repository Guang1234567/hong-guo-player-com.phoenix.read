package media

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestZZVmp4CacheMemHit(t *testing.T) {
	dir := t.TempDir()
	c := newVmp4Cache(dir, 1<<20)
	ctx := context.Background()

	calls := 0
	payload := []byte("sample-payload-001")
	first, err := c.GetOrCompute(ctx, "s1", "e1", "video", 0, func() ([]byte, error) {
		calls++
		return payload, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, payload) {
		t.Fatalf("first=%q", first)
	}
	// 第二次应命中内存，不再 compute。
	second, err := c.GetOrCompute(ctx, "s1", "e1", "video", 0, func() ([]byte, error) {
		calls++
		return nil, os.ErrNotExist
	})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("compute called %d times, want 1", calls)
	}
	if !bytes.Equal(second, payload) {
		t.Errorf("second=%q", second)
	}
}

func TestZZVmp4CacheDiskReadback(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	c1 := newVmp4Cache(dir, 1<<20)
	payload := []byte("persisted-sample")
	if _, err := c1.GetOrCompute(ctx, "series-9", "episode-77", "audio", 3, func() ([]byte, error) {
		return payload, nil
	}); err != nil {
		t.Fatal(err)
	}

	// 新实例（空内存）共享同一磁盘根，应从磁盘回读，不再 compute。
	c2 := newVmp4Cache(dir, 1<<20)
	computeCalled := false
	data, err := c2.GetOrCompute(ctx, "series-9", "episode-77", "audio", 3, func() ([]byte, error) {
		computeCalled = true
		return nil, os.ErrNotExist
	})
	if err != nil {
		t.Fatal(err)
	}
	if computeCalled {
		t.Error("disk miss: compute should not run")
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

func TestZZVmp4CacheSingleflight(t *testing.T) {
	dir := t.TempDir()
	c := newVmp4Cache(dir, 1<<20)
	ctx := context.Background()

	var calls int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = c.GetOrCompute(ctx, "s", "e", "video", 0, func() ([]byte, error) {
				atomic.AddInt32(&calls, 1)
				time.Sleep(60 * time.Millisecond)
				return []byte("x"), nil
			})
		}()
	}
	wg.Wait()
	if calls != 1 {
		t.Errorf("singleflight: compute called %d times, want 1", calls)
	}
}

func TestZZVmp4CacheLRU(t *testing.T) {
	dir := t.TempDir()
	// 内存上限 100 字节，每条 30 字节，放入 5 条后最早的应被淘汰。
	c := newVmp4Cache(dir, 100)
	ctx := context.Background()

	for i := 0; i < 5; i++ {
		payload := bytes.Repeat([]byte("a"), 30)
		if _, err := c.GetOrCompute(ctx, "s", "e", "video", i, func() ([]byte, error) {
			return payload, nil
		}); err != nil {
			t.Fatal(err)
		}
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
		"a/b\\c":               "a_b_c",
		"":                     "unknown",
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

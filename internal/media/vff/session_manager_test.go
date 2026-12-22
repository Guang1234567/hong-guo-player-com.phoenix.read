package vff

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestManagerNoOpCleanup(t *testing.T) {
	m := NewManager(nil, "", "")
	// 方案甲无缓存会话：清理 / 关闭调用应为 no-op，不应 panic。
	m.PruneIdle()
	m.CloseAll()
	// 空 cacheRoot 时淘汰 / 清缓存同样应为 no-op。
	m.EvictDisk(0)
	m.ClearDiskCache()
}

func TestEvictDiskReclaimsStaleTmp(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(nil, "", dir)

	epDir := filepath.Join(dir, "series", "episode")
	if err := os.MkdirAll(epDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(epDir, "1080p.tmp")
	fresh := filepath.Join(epDir, "720p.tmp")
	keep := filepath.Join(epDir, "1080p.mp4")
	for _, f := range []string{stale, fresh, keep} {
		if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// 陈旧临时文件：1 小时前（远超 tmpStaleAge），应被回收。
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}

	// 水位给足：只验证残留 .tmp 回收，不触发 .mp4 LRU 淘汰。
	m.EvictDisk(1 << 30)

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("stale .tmp should be reclaimed, stat err=%v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Errorf("fresh .tmp must be kept, stat err=%v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("kept .mp4 must remain, stat err=%v", err)
	}
}

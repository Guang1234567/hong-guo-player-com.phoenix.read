package vff

import "testing"

func TestManagerNoOpCleanup(t *testing.T) {
	m := NewManager(nil, "")
	// 方案甲无缓存会话：清理 / 关闭调用应为 no-op，不应 panic。
	m.PruneIdle()
	m.CloseAll()
}

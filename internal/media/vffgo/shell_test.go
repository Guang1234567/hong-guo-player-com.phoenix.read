package vffgo

import (
	"net"
	"net/http"
	"testing"
	"time"
)

// newTestRoute 起一条真实本地 listener + 空子 server 的外壳会话句柄，供 route 表 /
// 回收测试直接注入；lastUsed 由调用方控制（模拟空闲时长）。
func newTestRoute(t *testing.T, token string, lastUsed int64) *vffgoRoute {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	rt := &vffgoRoute{
		token:  token,
		ln:     ln,
		cancel: func() {},
		server: &http.Server{Handler: http.NewServeMux()},
	}
	rt.lastUsed.Store(lastUsed)
	go func() { _ = rt.server.Serve(ln) }()
	t.Cleanup(func() {
		_ = rt.server.Close()
		_ = ln.Close()
	})
	return rt
}

// listenerClosed 探测本地 listener 是否已释放：Dial 失败即视为已关闭。
func listenerClosed(ln net.Listener) bool {
	c, err := net.DialTimeout("tcp", ln.Addr().String(), 200*time.Millisecond)
	if c != nil {
		_ = c.Close()
	}
	return err != nil
}

func newTestManager() *Manager {
	return NewManager(&fakeBackend{}, "", 0)
}

// TestCloseSessionRemovesHandleAndClosesListener：Close 摘除句柄并释放 listener。
func TestCloseSessionRemovesHandleAndClosesListener(t *testing.T) {
	m := newTestManager()
	rt := newTestRoute(t, "tok-a", time.Now().Unix())
	m.routes["tok-a"] = rt

	m.CloseSession("tok-a")

	if _, ok := m.routes["tok-a"]; ok {
		t.Fatal("handle should be removed after close")
	}
	if !listenerClosed(rt.ln) {
		t.Fatal("listener should be closed after close")
	}
}

// TestCloseSessionUnknownIsNoop：关闭不存在的会话不 panic。
func TestCloseSessionUnknownIsNoop(t *testing.T) {
	m := newTestManager()
	m.CloseSession("nope")
}

// TestResetReclaimsAllRoutesAndSessions：Reset 关闭全部外壳会话、清空计划表与会话缓存。
func TestResetReclaimsAllRoutesAndSessions(t *testing.T) {
	m := newTestManager()
	a := newTestRoute(t, "tok-a", time.Now().Unix())
	b := newTestRoute(t, "tok-b", time.Now().Unix())
	m.routes["tok-a"] = a
	m.routes["tok-b"] = b
	m.sessions.Store("plan-a", "stale-plan")

	m.Reset()

	if len(m.routes) != 0 {
		t.Fatalf("routes should be empty after reset, got %d", len(m.routes))
	}
	if !listenerClosed(a.ln) || !listenerClosed(b.ln) {
		t.Fatal("reset should close all listeners")
	}
	if _, ok := m.sessions.Load("plan-a"); ok {
		t.Fatal("sessions should be cleared after reset")
	}
}

// TestPruneIdleEvictsStale：空闲超 TTL 的会话被淘汰并释放 listener，新近会话保留。
func TestPruneIdleEvictsStale(t *testing.T) {
	m := newTestManager()
	stale := newTestRoute(t, "tok-stale", time.Now().Add(-vffgoRouteTTL).Add(-time.Minute).Unix())
	fresh := newTestRoute(t, "tok-fresh", time.Now().Unix())
	m.routes["tok-stale"] = stale
	m.routes["tok-fresh"] = fresh

	m.PruneIdle()

	if _, ok := m.routes["tok-stale"]; ok {
		t.Fatal("stale session should be pruned")
	}
	if !listenerClosed(stale.ln) {
		t.Fatal("stale listener should be closed")
	}
	if _, ok := m.routes["tok-fresh"]; !ok {
		t.Fatal("fresh session should be retained")
	}
}

// TestPruneIdleEvictsOldestWhenOverLimit：未过期但超条数上限时，按最后使用时间淘汰最旧若干条。
func TestPruneIdleEvictsOldestWhenOverLimit(t *testing.T) {
	m := newTestManager()
	now := time.Now().Unix()
	var oldest *vffgoRoute
	for i := 0; i < vffgoMaxRoutes+1; i++ {
		rt := newTestRoute(t, "tok-"+string(rune('a'+i)), now-int64(i))
		m.routes[rt.token] = rt
		if i == vffgoMaxRoutes {
			oldest = rt
		}
	}

	m.PruneIdle()

	if len(m.routes) != vffgoMaxRoutes {
		t.Fatalf("retained = %d, want %d", len(m.routes), vffgoMaxRoutes)
	}
	if _, ok := m.routes[oldest.token]; ok {
		t.Fatal("oldest session should be evicted when over limit")
	}
	if !listenerClosed(oldest.ln) {
		t.Fatal("evicted oldest listener should be closed")
	}
}

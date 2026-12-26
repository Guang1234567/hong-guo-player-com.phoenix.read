package vffgo

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sort"
	"sync/atomic"
	"time"
)

// 外壳会话兜底回收口径：listener 占用本地端口资源，空闲 TTL 短于内核虚拟 MP4 会话；
// 条数上限兜住前端漏调 CloseSession（HMR / 异常退出）造成的 listener 累积。
const (
	vffgoRouteTTL    = 10 * time.Minute
	vffgoMaxRoutes   = 6
	vffgoRouteAccept = 15 * time.Second
	vffgoRouteIdle   = 120 * time.Second
)

// vffgoRoute 是一条 vffgo 外壳会话句柄：绑定一个独立随机端口的子 http.Server、一份
// OpenSession 时取到的 entry 快照（句柄快照，请求期免回主表），以及会话上下文。
type vffgoRoute struct {
	token  string
	src    Source
	ln     net.Listener
	server *http.Server
	cancel context.CancelFunc

	lastUsed atomic.Int64
}

// OpenSession 控制面入口：按 token 查主表 entry 快照，再为该会话开一个 127.0.0.1
// 随机端口的子 mux。返回媒体绝对地址与会话 token。查表/准入/内核分发经 Backend 端口，
// 本外壳只管 listener 生命周期与 route 表。
func (m *Manager) OpenSession(ctx context.Context, token string) (mediaURL, sessionToken string, err error) {
	src, ok := m.backend.LookupSource(token)
	if !ok {
		return "", "", errors.New("stream entry missing after resolve: " + token)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", "", err
	}

	routeCtx, cancel := context.WithCancel(context.Background())
	// routeCtx 保留给数据面：请求 ctx 经 AfterFunc(routeCtx, cancel) 绑定，会话关闭时在飞请求随之终止。
	_ = routeCtx
	rt := &vffgoRoute{token: token, src: src, ln: ln, cancel: cancel}
	rt.lastUsed.Store(time.Now().Unix())

	mux := http.NewServeMux()
	mux.HandleFunc("/"+token, func(w http.ResponseWriter, r *http.Request) {
		m.serveRoute(rt, w, r)
	})
	rt.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: vffgoRouteAccept,
		IdleTimeout:       vffgoRouteIdle,
	}

	m.mu.Lock()
	m.routes[token] = rt
	m.mu.Unlock()

	go func() {
		if serveErr := rt.server.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			m.backend.Logf("vffgo route serve failed episode=%s: %v", rt.src.EpisodeID, serveErr)
		}
	}()

	return "http://" + ln.Addr().String() + "/" + token, token, nil
}

// CloseSession 关闭指定会话：摘句柄、取消会话上下文、关闭 listener 与子 server。
// 内核虚拟会话与缓存不清（跨会话复用）。
func (m *Manager) CloseSession(token string) {
	m.mu.Lock()
	rt, ok := m.routes[token]
	if ok {
		delete(m.routes, token)
	}
	m.mu.Unlock()
	if !ok {
		return
	}
	rt.cancel()
	_ = rt.server.Close()
	_ = rt.ln.Close()
}

// CloseAllRoutes 关闭全部外壳会话：摘句柄、取消会话上下文、关闭 listener 与子 server。
// 供模式生命周期 Reset 整族回收；逐条复用 CloseSession 的释放口径。
func (m *Manager) CloseAllRoutes() {
	m.mu.Lock()
	tokens := make([]string, 0, len(m.routes))
	for tok := range m.routes {
		tokens = append(tokens, tok)
	}
	m.mu.Unlock()
	for _, tok := range tokens {
		m.CloseSession(tok)
	}
}

// PruneIdle 兜底回收空闲超时或超出条数上限的外壳会话。正常路径由前端 CloseSession
// 主动摘句柄并关闭 listener；本方法只兜住漏调（HMR / 异常退出）造成的残留。
// 正在播放的会话 lastUsed 随数据面请求持续刷新，不会被误淘汰。由上层 cleanupLoop 周期驱动。
func (m *Manager) PruneIdle() {
	m.mu.Lock()
	if len(m.routes) == 0 {
		m.mu.Unlock()
		return
	}
	idleCutoff := time.Now().Add(-vffgoRouteTTL).Unix()

	var stale []*vffgoRoute
	for tok, rt := range m.routes {
		if rt.lastUsed.Load() < idleCutoff {
			stale = append(stale, rt)
			delete(m.routes, tok)
		}
	}
	// 超上限：按最后使用时间升序，淘汰最旧的若干条。
	if len(m.routes) > vffgoMaxRoutes {
		ordered := make([]*vffgoRoute, 0, len(m.routes))
		for _, rt := range m.routes {
			ordered = append(ordered, rt)
		}
		sort.Slice(ordered, func(i, j int) bool {
			return ordered[i].lastUsed.Load() < ordered[j].lastUsed.Load()
		})
		for _, rt := range ordered[:len(ordered)-vffgoMaxRoutes] {
			delete(m.routes, rt.token)
			stale = append(stale, rt)
		}
	}
	m.mu.Unlock()

	for _, rt := range stale {
		rt.cancel()
		_ = rt.server.Close()
		_ = rt.ln.Close()
	}
}

// serveRoute 子 mux 数据面入口：刷新 lastUsed；快照过期再兜底回主表查表；准入（私有编码/
// 独立音轨/过期）与内核分发交 Backend 判定后由 ServeSource 出流。
func (m *Manager) serveRoute(rt *vffgoRoute, w http.ResponseWriter, r *http.Request) {
	rt.lastUsed.Store(time.Now().Unix())

	src := rt.src
	if !src.ExpiresAt.IsZero() && time.Now().After(src.ExpiresAt) {
		if refreshed, ok := m.backend.LookupSource(rt.token); ok {
			src = refreshed
			rt.src = refreshed
		}
	}
	if ok, status, message := m.backend.Admit(src); !ok {
		http.Error(w, message, status)
		return
	}
	m.ServeSource(w, r, src)
}

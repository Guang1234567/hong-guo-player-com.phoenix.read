package vff

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/singleflight"
)

// Manager 聚合 vff 链路的注入配置。
//
// 方案甲（每请求新建）：每条播放请求打开一条独立的 Demuxer 连接，请求结束即关闭，
// 不跨请求复用。回源 https 连接在两次请求之间可能被静默掐断；若复用旧上下文再
// seek/read，库内会解引用已损坏的流表/索引指针，触发原生访问违例（0xc0000005，
// Go 层无法 recover）。因此不复用连接：打开失败以 Go error 返回，下一条请求重新
// open_input，会话生命周期限定在单次 HTTP 请求内。
type Manager struct {
	backend Backend
	dllDir  string // ffmpeg dll 所在目录，打开 Demuxer 时使用
	cacheRoot string // 整集落盘缓存根目录（<CacheDir>/vff/cache）；空表示不落盘
	flight   *singleflight.Group[string] // 同集同清晰度并发单飞，只 remux 一次
}

// NewManager 构造 vff 管理器。dllDir 为 ffmpeg dll 目录（空则按系统搜索路径加载）；
// cacheRoot 为整集落盘缓存根目录（空则禁用落盘缓存，回退纯直喂）。
func NewManager(b Backend, dllDir, cacheRoot string) *Manager {
	return &Manager{
		backend:  b,
		dllDir:   dllDir,
		cacheRoot: cacheRoot,
		flight:   singleflight.New[string](),
	}
}

// Backend 回落后端能力端口。
func (m *Manager) Backend() Backend { return m.backend }

// DllDir ffmpeg dll 目录。
func (m *Manager) DllDir() string { return m.dllDir }

// Available 报告 ffmpeg 库绑定是否就绪（dll 可加载、所需符号可解析）。
// 底层 binding.Load 由 sync.Once 缓存：首次调用触发加载，失败即标记不可用，
// 后续调用不会反复重试。非 Windows 平台绑定恒为不可用。
func (m *Manager) Available() bool {
	b, err := binding.Load(m.dllDir)
	if err != nil {
		m.backend.Logf("vff binding unavailable (dll dir %s): %v", m.dllDir, err)
		return false
	}
	if b == nil || !b.Available() {
		m.backend.Logf("vff binding unavailable: proc set incomplete (dll dir %s)", m.dllDir)
		return false
	}
	return true
}

// Session 为本次请求新建一条独立会话（打开 Demuxer）。返回的 Session 由调用方
// 在请求结束后调用 Close 释放；Manager 不缓存、不复用。
func (m *Manager) Session(src Source) (*Session, error) {
	dem, err := binding.OpenDemuxer(m.dllDir, src.URL, binding.OpenConfig{KeyHex: src.KeyHex})
	if err != nil {
		return nil, err
	}
	return &Session{source: src, dem: dem, anchors: newAnchorTable()}, nil
}

// PruneIdle 方案甲无缓存会话，保留为 no-op 以兼容上层定时清理调用。
func (m *Manager) PruneIdle() {}

// CloseAll 方案甲无缓存会话，保留为 no-op 以兼容上层关闭调用。
func (m *Manager) CloseAll() {}

// Reset 按模式生命周期回收：重建 remux 单飞组。方案甲无内存会话/缓存，磁盘落盘不在此回收。
func (m *Manager) Reset() {
	m.flight = singleflight.New[string]()
}

// serveFile 按静态落盘文件做 Range 分发（http.ServeContent 原生支持 206）。
// 命中后刷新访问时间作为磁盘 LRU 依据。
func (m *Manager) serveFile(w http.ResponseWriter, r *http.Request, mp4 string) {
	f, err := os.Open(mp4)
	if err != nil {
		m.backend.Logf("vff cached open episode file=%s: %v", mp4, err)
		http.Error(w, "vff cached file unavailable", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		http.Error(w, "vff cached file stat failed", http.StatusInternalServerError)
		return
	}
	_ = os.Chtimes(mp4, time.Now(), time.Now())

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	http.ServeContent(w, r, filepath.Base(mp4), info.ModTime(), f)
}

// buildCached 把整集从头 remux 落盘到缓存文件。已就绪直接返回路径；否则打开会话先写
// .tmp，成功后原子改名并落 .done 标记；失败回滚临时文件、清理半成品并关闭会话。
// 落盘用完整 fMP4 分片口径（非 empty_moov，init 段写正常 moov），保留包内原始 PTS/DTS，
// 不归零平移；分片 muxer 不要求 seekable 输出，适配当前只写不 seek 的自定义 AVIO。
func (m *Manager) buildCached(src Source) (string, error) {
	if mp4, ok := m.ready(src); ok {
		return mp4, nil
	}
	mp4, done, tmp := m.cachePaths(src)
	if err := os.MkdirAll(filepath.Dir(mp4), 0o755); err != nil {
		return "", fmt.Errorf("mkdir vff cache dir: %w", err)
	}

	se, err := m.Session(src)
	if err != nil {
		return "", err
	}
	defer se.Close()

	tf, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return "", fmt.Errorf("open tmp file: %w", err)
	}

	mux, err := NewMuxer(se.Demuxer(), tf,
		// 落盘完整 fMP4：按关键帧分片、去掉 empty_moov（init 段写正常 moov）。
		// 分片 muxer 不要求 seekable 输出，适配当前只写不 seek 的自定义 AVIO。
		WithMovFlags("frag_keyframe+default_base_moof"),
		WithNormalizeTS(false))
	if err != nil {
		tf.Close()
		_ = os.Remove(tmp)
		return "", err
	}

	if err := se.WithDemuxer(func(dem *binding.Demuxer) error { return RemuxAndClose(dem, mux) }); err != nil {
		tf.Close()
		_ = os.Remove(tmp)
		_ = os.Remove(mp4)
		_ = os.Remove(done)
		return "", err
	}

	if err := tf.Close(); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	if err := os.Rename(tmp, mp4); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	// 就绪标记：空文件；ready() 据此判定产物完整可用。
	if err := os.WriteFile(done, nil, 0o644); err != nil {
		_ = os.Remove(mp4)
		_ = os.Remove(done)
		return "", err
	}
	return mp4, nil
}

// ensureCached 单飞包裹 buildCached：同集同清晰度并发只 remux 一次，其余等待复用产物。
func (m *Manager) ensureCached(ctx context.Context, src Source) (string, error) {
	return m.flight.Do(ctx, cacheKey(src), func() (string, error) {
		return m.buildCached(src)
	})
}

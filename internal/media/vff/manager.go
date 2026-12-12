package vff

import "github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"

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
}

// NewManager 构造 vff 管理器。dllDir 为 ffmpeg dll 目录（空则按系统搜索路径加载）。
func NewManager(b Backend, dllDir string) *Manager {
	return &Manager{backend: b, dllDir: dllDir}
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

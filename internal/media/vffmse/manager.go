package vffmse

import (
	"context"
	"sync"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// Manager 聚合 vffmse 链路的注入配置。
//
// 方案甲（每请求新建）：每条 play 请求打开一条独立的 Demuxer，请求结束即关闭，不跨
// 请求复用会话。回源 https 连接在两次请求之间可能被静默掐断；复用旧上下文再
// seek/read 会解引用已损坏的流表/索引指针，触发原生访问违例（0xc0000005，Go 层
// 无法 recover）。会话生命周期限定在单次 HTTP 请求内，与 vff 相同的会话策略。
type Manager struct {
	backend Backend
	dllDir  string // ffmpeg dll 所在目录，打开 Demuxer 时使用

	// parsed 按流缓存静态样本表（episode|definition|codec|keyHex → *mp4box.ParsedMp4）。
	// 上层 Service 已缓存一份，子包再缓存一层避免每请求重复走端口；取表失败不缓存，下次重试。
	parsed sync.Map
}

// NewManager 构造 vffmse 管理器。dllDir 为 ffmpeg dll 所在目录（空则按系统搜索路径加载）。
func NewManager(b Backend, dllDir string) *Manager {
	return &Manager{backend: b, dllDir: dllDir}
}

// Backend 回落后端能力端口。
func (m *Manager) Backend() Backend { return m.backend }

// ParsedTable 暴露静态样本表查询（内部 parsedTable 的导出包装），供 global 子包读取整集
// 时长等元数据；取表失败返回错误，调用方不阻断播放、留前端按剧集元数据兜底。
func (m *Manager) ParsedTable(ctx context.Context, src Source) (*mp4box.ParsedMp4, error) {
	return m.parsedTable(ctx, src)
}

// DllDir ffmpeg dll 目录。
func (m *Manager) DllDir() string { return m.dllDir }

// parsedTable 取（并缓存）该流的静态样本表。取表失败不缓存、返回错误，调用方据此回退
// 库内现场 seek 路径；不把失败结果钉死在缓存里。
func (m *Manager) parsedTable(ctx context.Context, src Source) (*mp4box.ParsedMp4, error) {
	key := src.EpisodeID + "|" + src.Definition + "|" + src.Codec + "|" + src.KeyHex
	if v, ok := m.parsed.Load(key); ok {
		return v.(*mp4box.ParsedMp4), nil
	}
	parsed, err := m.backend.ParsedMoovVffMse(ctx, src)
	if err != nil {
		return nil, err
	}
	m.parsed.Store(key, parsed)
	return parsed, nil
}

// Available 报告 ffmpeg 库绑定是否就绪（dll 可加载、所需符号可解析）。
// 底层 binding.Load 由 sync.Once 缓存：首次调用触发加载，失败即标记不可用，
// 后续调用不会反复重试。非 Windows 平台绑定恒为不可用。
func (m *Manager) Available() bool {
	b, err := binding.Load(m.dllDir)
	if err != nil {
		m.backend.Logf("vffmse binding unavailable (dll dir %s): %v", m.dllDir, err)
		return false
	}
	if b == nil || !b.Available() {
		m.backend.Logf("vffmse binding unavailable: proc set incomplete (dll dir %s)", m.dllDir)
		return false
	}
	return true
}

// PruneIdle 方案甲无媒体会话，保留为 no-op 以兼容上层定时清理调用。
func (m *Manager) PruneIdle() {}

// CloseAll 方案甲无媒体会话，保留为 no-op 以兼容上层关闭调用。
func (m *Manager) CloseAll() {}

// Reset 按模式生命周期回收：清空静态样本表缓存。
func (m *Manager) Reset() {
	m.parsed.Range(func(k, _ any) bool {
		m.parsed.Delete(k)
		return true
	})
}

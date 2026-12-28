package vffgo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sync"
	"time"
)

// vffgoSessionTTL 原样代理计划（头部补丁 + 加密区间表 + 头部前缀）在内存中保留的最长空闲时间；
// 超时由上层 cleanupLoop 经 PruneSessions 淘汰，避免长时间浏览多集后计划无限累积。
const vffgoSessionTTL = 30 * time.Minute

// Manager 聚合一条 vffgo 直喂链路所需的全部内部状态：密文 chunk 二级缓存、原样代理计划表、
// 独立随机端口会话外壳（route 表 + listener）。它由 media 父包适配层持有并注入 Backend
// 适配；api/binding 只经 media 门面转发，不直接接触本子包。
type Manager struct {
	backend Backend

	cache    *vffgoCache
	sessions sync.Map

	// 外壳 route 表：每会话一个 127.0.0.1 随机端口子 mux 的句柄生命周期。
	mu     sync.Mutex
	routes map[string]*vffgoRoute
}

// NewManager 构造 vffgo 内核管理器。cacheRoot 为密文 chunk 磁盘缓存根目录，diskMaxBytes
// 为磁盘水位上限（<=0 表示不淘汰磁盘）。
func NewManager(b Backend, cacheRoot string, diskMaxBytes int64) *Manager {
	return &Manager{
		backend: b,
		cache:   newVffgoCache(cacheRoot, diskMaxBytes),
		routes:  make(map[string]*vffgoRoute),
	}
}

// sessionKey 与计划缓存对齐：episode|definition|codec|keyHex 的摘要前 16 字节。
func sessionKey(src Source) string {
	h := sha256.Sum256([]byte(src.EpisodeID + "|" + src.Definition + "|" + src.Codec + "|" + src.KeyHex))
	return hex.EncodeToString(h[:16])
}

// session 取（或构建并缓存）一条流的原样代理计划。
func (m *Manager) session(ctx context.Context, src Source) (*cencPlan, error) {
	key := sessionKey(src)
	if v, ok := m.sessions.Load(key); ok {
		p := v.(*cencPlan)
		p.touch()
		return p, nil
	}
	p, err := newCencPlan(ctx, m, src)
	if err != nil {
		return nil, err
	}
	m.sessions.Store(key, p)
	return p, nil
}

// dlWriteChunk 下载落盘单次喂给计划的字节段大小：限制单段回源与内存占用，
// 避免缓存为空时 nextHoleEnd 直接返到文件尾、一次性拉整集密文。
const dlWriteChunk = 2 << 20

// DownloadOriginalShell 按上游原壳把整集明文流式写入 w：头部补丁 + span 就地解密，
// clear 段与盒间隙原样透传，不重排样本、不重建 moov。返回上游原长（写出字节数）。
// 供后端下载落盘复用在线原壳计划；w 的打开/关闭/提交由调用方负责。
func (m *Manager) DownloadOriginalShell(ctx context.Context, src Source, w io.Writer) (int64, error) {
	p, err := m.session(ctx, src)
	if err != nil {
		return 0, err
	}
	total := p.totalBytes()
	if total == 0 {
		return 0, errors.New("empty media")
	}
	// 按固定段循环喂给计划：段内回源 ≤ dlWriteChunk，密文边解边写，不在内存囤整集。
	for pos := int64(0); pos < int64(total); {
		hi := min(pos+dlWriteChunk-1, int64(total-1))
		if err := p.serveRange(ctx, m, uint64(pos), uint64(hi), w, nil); err != nil {
			return 0, err
		}
		pos = hi + 1
	}
	return int64(total), nil
}

// PruneSessions 淘汰空闲超过 TTL 的原样代理计划。
func (m *Manager) PruneSessions() {
	cutoff := time.Now().Add(-vffgoSessionTTL).Unix()
	m.sessions.Range(func(k, v any) bool {
		p := v.(*cencPlan)
		if p.lastUsed.Load() < cutoff {
			m.sessions.Delete(k)
		}
		return true
	})
}

// ClearCache 清空双层段包内存缓存。
func (m *Manager) ClearCache() { m.cache.Clear() }

// Reset 按模式生命周期回收本族全部易变状态：关闭全部外壳会话、清空计划表与密文缓存。
// 顶层共享的解密器/样本表/清单缓存不在本方法回收范围。
func (m *Manager) Reset() {
	m.CloseAllRoutes()
	m.sessions.Range(func(k, _ any) bool {
		m.sessions.Delete(k)
		return true
	})
	m.ClearCache()
}

// EvictDisk 磁盘缓存已停用，空实现保留兼容上层调用。
func (m *Manager) EvictDisk() { m.cache.evictDisk() }

// Logf 转发内核日志打点，供外壳在不接触私有 backend 的前提下记录。
func (m *Manager) Logf(format string, args ...any) {
	m.backend.Logf(format, args...)
}

// cacheDiag 返回缓存层诊断计数快照，供访问日志评估 chunkSize 与淘汰命中率。
func (m *Manager) cacheDiag() string {
	return m.cache.diagSnapshot()
}

package vffgo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/parallel"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/singleflight"
)

// vffgoSessionTTL 虚拟 MP4 会话（moov + 布局）在内存中保留的最长空闲时间；
// 超时由上层 cleanupLoop 经 PruneSessions 淘汰，避免长时间浏览多集后会话无限累积。
const vffgoSessionTTL = 30 * time.Minute

// Manager 聚合一条 vffgo 直喂链路所需的全部内部状态：样本明文二级缓存、虚拟会话表、
// 独立随机端口会话外壳（route 表 + listener）、回源限流与簇单飞去重。它由 media 父包
// 适配层持有并注入 Backend 适配；api/binding 只经 media 门面转发，不直接接触本子包。
type Manager struct {
	backend Backend

	cache    *vffgoCache
	sessions sync.Map
	fetchSem *parallel.Semaphore
	flight   *singleflight.Group[clusterResult]

	// 外壳 route 表：每会话一个 127.0.0.1 随机端口子 mux 的句柄生命周期。
	mu     sync.Mutex
	routes map[string]*vffgoRoute
}

// NewManager 构造 vffgo 内核管理器。cacheRoot 为样本明文磁盘缓存根目录，diskMaxBytes
// 为磁盘水位上限（<=0 表示不淘汰磁盘）。
func NewManager(b Backend, cacheRoot string, diskMaxBytes int64) *Manager {
	return &Manager{
		backend:  b,
		cache:    newVffgoCache(cacheRoot, diskMaxBytes),
		fetchSem: parallel.NewSemaphore(1),
		flight:   singleflight.New[clusterResult](),
		routes:   make(map[string]*vffgoRoute),
	}
}

// sessionKey 与会话缓存对齐：episode|definition|codec|keyHex 的摘要前 16 字节。
func sessionKey(src Source) string {
	h := sha256.Sum256([]byte(src.EpisodeID + "|" + src.Definition + "|" + src.Codec + "|" + src.KeyHex))
	return hex.EncodeToString(h[:16])
}

// session 取（或构建并缓存）一条流的虚拟 MP4 会话。
func (m *Manager) session(ctx context.Context, src Source) (*vffgoSession, error) {
	key := sessionKey(src)
	if v, ok := m.sessions.Load(key); ok {
		se := v.(*vffgoSession)
		se.touch()
		return se, nil
	}
	se, err := m.buildSession(ctx, src)
	if err != nil {
		return nil, err
	}
	se.lastUsed.Store(time.Now().Unix())
	m.sessions.Store(key, se)
	return se, nil
}

// buildSession 经 Backend 取解析样本表，构建布局与渐进 moov，落成虚拟会话。
func (m *Manager) buildSession(ctx context.Context, src Source) (*vffgoSession, error) {
	buildStart := time.Now()
	parsed, err := m.backend.ParsedMoov(ctx, src)
	if err != nil {
		return nil, err
	}
	layout := BuildVirtualLayout(parsed)
	moov := BuildProgressiveMoov(parsed, layout)
	m.backend.Logf("vffgo session build episode=%s samples=%d moov=%dB %s",
		src.EpisodeID, len(layout.Samples), len(moov), time.Since(buildStart).Round(time.Millisecond))
	m.backend.Logf("vffgo layout diag episode=%s %s", src.EpisodeID, layoutSampleDiag(layout.Samples))
	return &vffgoSession{
		source:  src,
		parsed:  parsed,
		layout:  layout,
		ftyp:    FtypBox(),
		moov:    moov,
		mdatHdr: MdatHeader(layout.MdatBytes),
	}, nil
}

// PruneSessions 淘汰空闲超过 TTL 的虚拟 MP4 会话。
func (m *Manager) PruneSessions() {
	cutoff := time.Now().Add(-vffgoSessionTTL).Unix()
	m.sessions.Range(func(k, v any) bool {
		se := v.(*vffgoSession)
		if se.lastUsed.Load() < cutoff {
			m.sessions.Delete(k)
		}
		return true
	})
}

// ClearCache 清空双层段包内存缓存。
func (m *Manager) ClearCache() { m.cache.Clear() }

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

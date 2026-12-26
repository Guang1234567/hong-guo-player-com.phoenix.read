package vmp4

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/parallel"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/singleflight"
)

// vmp4SessionTTL 虚拟 MP4 会话（moov + 布局）在内存中保留的最长空闲时间；
// 超时由上层 cleanupLoop 经 PruneSessions 淘汰，避免长时间浏览多集后会话无限累积。
const vmp4SessionTTL = 30 * time.Minute

// Manager 聚合一条方案 B 链路所需的全部内部状态：样本明文二级缓存、虚拟会话表、
// 回源限流与簇单飞去重。它由上层 media.Service 持有并注入 Backend 适配层。
type Manager struct {
	backend Backend

	cache    *vmp4Cache
	sessions sync.Map
	fetchSem *parallel.Semaphore
	flight   *singleflight.Group[clusterResult]
}

// NewManager 构造 vmp4 管理器。cacheRoot 为样本明文磁盘缓存根目录，diskMaxBytes
// 为磁盘水位上限（<=0 表示不淘汰磁盘）。
func NewManager(b Backend, cacheRoot string, diskMaxBytes int64) *Manager {
	return &Manager{
		backend:  b,
		cache:    newVmp4Cache(cacheRoot, diskMaxBytes),
		fetchSem: parallel.NewSemaphore(1),
		flight:   singleflight.New[clusterResult](),
	}
}

// sessionKey 与会话缓存对齐：episode|definition|codec|keyHex 的摘要前 16 字节。
func sessionKey(src Source) string {
	h := sha256.Sum256([]byte(src.EpisodeID + "|" + src.Definition + "|" + src.Codec + "|" + src.KeyHex))
	return hex.EncodeToString(h[:16])
}

// session 取（或构建并缓存）一条流的虚拟 MP4 会话。
func (m *Manager) session(ctx context.Context, src Source) (*vmp4Session, error) {
	key := sessionKey(src)
	if v, ok := m.sessions.Load(key); ok {
		se := v.(*vmp4Session)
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
func (m *Manager) buildSession(ctx context.Context, src Source) (*vmp4Session, error) {
	buildStart := time.Now()
	parsed, err := m.backend.ParsedMoov(ctx, src)
	if err != nil {
		return nil, err
	}
	layout := BuildVirtualLayout(parsed)
	moov := BuildProgressiveMoov(parsed, layout)
	m.backend.Logf("vmp4 session build episode=%s samples=%d moov=%dB %s",
		src.EpisodeID, len(layout.Samples), len(moov), time.Since(buildStart).Round(time.Millisecond))
	return &vmp4Session{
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
	cutoff := time.Now().Add(-vmp4SessionTTL).Unix()
	m.sessions.Range(func(k, v any) bool {
		se := v.(*vmp4Session)
		if se.lastUsed.Load() < cutoff {
			m.sessions.Delete(k)
		}
		return true
	})
}

// ClearCache 清空内存样本缓存（磁盘文件由上层整目录删除）。
func (m *Manager) ClearCache() { m.cache.Clear() }

// Reset 按模式生命周期回收本族易变状态：清空虚拟会话表、明文样本缓存，并重建簇单飞组。
// 磁盘落盘产物不在本方法回收范围。
func (m *Manager) Reset() {
	m.sessions.Range(func(k, _ any) bool {
		m.sessions.Delete(k)
		return true
	})
	m.ClearCache()
	m.flight = singleflight.New[clusterResult]()
}

// EvictDisk 按磁盘 LRU 淘汰样本 .bin 文件，回落到磁盘水位线。
func (m *Manager) EvictDisk() { m.cache.evictDisk() }

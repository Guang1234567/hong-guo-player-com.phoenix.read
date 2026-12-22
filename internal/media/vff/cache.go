package vff

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// 落盘缓存布局（B1 阶段 1 骨架）：
//
//	<cacheRoot>/<seriesID>/<episodeID>/<definition>.mp4
//	同目录 <definition>.done 就绪标记；写入先落 <definition>.tmp，写完原子改名。
//
// 阶段 1 仅搭路径解析、就绪判定、静态分发与磁盘 LRU 淘汰骨架；落盘生成（remux
// 写文件、口径切换）在阶段 2 填充。未就绪时 ServeSource 暂回退现有库内 remux 直喂。

// vffSafeID 去除路径分隔与目录穿越字符，保证 id 只作为单级目录名。
func vffSafeID(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Map(func(r rune) rune {
		switch r {
		case '/', '\\', '.', ':':
			return '_'
		}
		return r
	}, s)
	if s == "" || s == "_" {
		return "unknown"
	}
	return filepath.Base(s)
}

// cacheKey 会话缓存键：episode|definition|codec|keyHex 摘要前 16 字节，
// 避免把特殊字符 / 敏感信息落进磁盘路径。
func cacheKey(src Source) string {
	h := sha256.Sum256([]byte(src.EpisodeID + "|" + src.Definition + "|" + src.Codec + "|" + src.KeyHex))
	return hex.EncodeToString(h[:16])
}

// cachePaths 解析一集一清晰度对应的落盘产物路径。
func (m *Manager) cachePaths(src Source) (mp4, done, tmp string) {
	dir := filepath.Join(m.cacheRoot, vffSafeID(src.SeriesID), vffSafeID(src.EpisodeID))
	name := vffSafeID(src.Definition)
	mp4 = filepath.Join(dir, name+".mp4")
	done = filepath.Join(dir, name+".done")
	tmp = filepath.Join(dir, name+".tmp")
	return mp4, done, tmp
}

// ready 判定落盘产物是否就绪：mp4 与 done 均存在且 mp4 非空。
// 命中返回 mp4 路径；未就绪返回空串与 false。
func (m *Manager) ready(src Source) (string, bool) {
	mp4, done, _ := m.cachePaths(src)
	info, err := os.Stat(mp4)
	if err != nil || info.Size() <= 0 {
		return "", false
	}
	if _, err := os.Stat(done); err != nil {
		return "", false
	}
	return mp4, true
}

// diskItem 磁盘淘汰记账条目。
type diskItem struct {
	path    string
	size    int64
	modTime time.Time
}

// tmpStaleAge 判定落盘 .tmp 为崩溃残留的陈旧年龄：正在写入的临时文件年龄必然远小于
// 该值（单集 remux 仅数秒），周期清理只回收超过该年龄的残留 .tmp，避免删掉在写文件。
const tmpStaleAge = 10 * time.Minute

// EvictDisk 按磁盘 LRU（最旧 mtime 优先）淘汰落盘 .mp4，回落到 diskMaxBytes 水位线。
// 淘汰 .mp4 时同步删除同名 .done 标记；Walk 阶段顺手清理超过陈旧阈值的崩溃残留 .tmp。
// diskMaxBytes<=0 或未配 cacheRoot 时不淘汰。
func (m *Manager) EvictDisk(diskMaxBytes int64) {
	if diskMaxBytes <= 0 || m.cacheRoot == "" {
		return
	}
	var items []diskItem
	var total int64
	staleCutoff := time.Now().Add(-tmpStaleAge)
	_ = filepath.Walk(m.cacheRoot, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		switch {
		case strings.HasSuffix(info.Name(), ".mp4"):
			items = append(items, diskItem{path: p, size: info.Size(), modTime: info.ModTime()})
			total += info.Size()
		case strings.HasSuffix(info.Name(), ".tmp"):
			// 崩溃残留：仅回收超过陈旧阈值的 .tmp；新 .tmp 留给在写会话，避免打断落盘。
			if info.ModTime().Before(staleCutoff) {
				_ = os.Remove(p)
			}
		}
		return nil
	})
	if total <= diskMaxBytes {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].modTime.Before(items[j].modTime) })
	limit := diskMaxBytes * 80 / 100
	for _, it := range items {
		if total <= limit {
			break
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
			_ = os.Remove(strings.TrimSuffix(it.path, ".mp4") + ".done")
		}
	}
}

// ClearDiskCache 整目录删除落盘缓存（退出 / 手动清缓存调用）。
func (m *Manager) ClearDiskCache() {
	if m.cacheRoot == "" {
		return
	}
	_ = os.RemoveAll(m.cacheRoot)
}

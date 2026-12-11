package media

import (
	"container/list"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 阶段 3：方案 B 样本明文二级缓存（内存 LRU + 磁盘落盘）+ singleflight。
//
// 缓存单元为单个解密后的样本（视频帧 / 音频包），键为
// `<seriesID>/<episodeID>/<track>/<sampleIdx>`。
// 磁盘目录布局：`<root>/<seriesID>/<episodeID>/<track>-<idx>.bin`，
// 同一部剧（series）的多集归拢到一级目录下。
//
// 读取顺序：内存 → 磁盘 → 回源解密（compute 回调，由 Service 注入）。
// 同一键并发未命中时，singleflight 只允许一个回源解密，其余等待结果后复用。

const (
	// vmp4MemMaxBytes 内存 LRU 软上限；一集明文样本通常数 MB，这里预留多集余量。
	vmp4MemMaxBytes = 256 << 20
	// vmp4MemWatermark 内存超上限后淘汰到该比例。
	vmp4MemWatermark = 80
)

type vmp4MemEntry struct {
	key  string
	size int64
	data []byte
	elem *list.Element
}

type vmp4Flight struct {
	done chan struct{}
	data []byte
	err  error
}

type vmp4Cache struct {
	root      string // transparent_proxy 根目录
	memMax    int64  // 内存字节上限
	diskMax   int64  // 磁盘字节上限

	mu       sync.Mutex
	mem      map[string]*vmp4MemEntry
	lru      *list.List
	memBytes int64

	inflight sync.Map // key -> *vmp4Flight
}

func newVmp4Cache(root string, diskMaxBytes int64) *vmp4Cache {
	memMax := int64(vmp4MemMaxBytes)
	if diskMaxBytes > 0 && diskMaxBytes < memMax {
		memMax = diskMaxBytes
	}
	return &vmp4Cache{
		root:    root,
		memMax:  memMax,
		diskMax: diskMaxBytes,
		mem:     make(map[string]*vmp4MemEntry),
		lru:     list.New(),
	}
}

// vmp4SafeID 去除路径分隔与目录穿越字符，保证 id 只作为单级目录名。
func vmp4SafeID(s string) string {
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

func (c *vmp4Cache) episodeDir(series, episode string) string {
	return filepath.Join(c.root, vmp4SafeID(series), vmp4SafeID(episode))
}

func (c *vmp4Cache) diskPath(series, episode, track string, idx int) string {
	return filepath.Join(c.episodeDir(series, episode), fmt.Sprintf("%s-%d.bin", track, idx))
}

func (c *vmp4Cache) memKey(series, episode, track string, idx int) string {
	return fmt.Sprintf("%s/%s/%s/%d", vmp4SafeID(series), vmp4SafeID(episode), track, idx)
}

// --- 内存 LRU ---

func (c *vmp4Cache) memGet(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.mem[key]
	if !ok {
		return nil, false
	}
	c.lru.MoveToFront(e.elem)
	return e.data, true
}

func (c *vmp4Cache) memPut(key string, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.mem[key]; ok {
		c.memBytes -= old.size
		c.lru.Remove(old.elem)
	}
	size := int64(len(data))
	e := &vmp4MemEntry{key: key, size: size, data: data}
	e.elem = c.lru.PushFront(e)
	c.mem[key] = e
	c.memBytes += size
	c.evictMemLocked()
}

// evictMemLocked 在持锁状态下按 LRU 淘汰尾部，直到回落到水位线以下。
func (c *vmp4Cache) evictMemLocked() {
	limit := c.memMax * vmp4MemWatermark / 100
	for c.memBytes > c.memMax && c.lru.Len() > 0 {
		tail := c.lru.Back()
		e := tail.Value.(*vmp4MemEntry)
		c.lru.Remove(tail)
		delete(c.mem, e.key)
		c.memBytes -= e.size
		if c.memBytes <= limit {
			break
		}
	}
}

// --- 磁盘 ---

func (c *vmp4Cache) diskGet(path string) ([]byte, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	// 读命中刷新访问时间，作为磁盘 LRU 依据。
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	return data, true
}

func (c *vmp4Cache) diskPut(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + "." + randomToken()[:8] + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Peek 只读查询样本明文：内存 → 磁盘；命中则回填内存。不回源、不 singleflight。
// 供批量回源路径先区分命中 / 未命中样本。
func (c *vmp4Cache) Peek(series, episode, track string, idx int) ([]byte, bool) {
	data, _, ok := c.peekSource(series, episode, track, idx)
	return data, ok
}

// peekSource 同 Peek，但额外返回命中来源层级（内存 / 磁盘 / 未命中），用于来源统计。
func (c *vmp4Cache) peekSource(series, episode, track string, idx int) ([]byte, cacheSource, bool) {
	key := c.memKey(series, episode, track, idx)
	if data, ok := c.memGet(key); ok {
		return data, srcMem, true
	}
	if data, ok := c.diskGet(c.diskPath(series, episode, track, idx)); ok {
		c.memPut(key, data)
		return data, srcDisk, true
	}
	return nil, srcMiss, false
}

// Put 直接写入样本明文（内存 LRU + 磁盘落盘）；落盘失败不阻断，内存仍保留。
func (c *vmp4Cache) Put(series, episode, track string, idx int, data []byte) {
	c.memPut(c.memKey(series, episode, track, idx), data)
	_ = c.diskPut(c.diskPath(series, episode, track, idx), data)
}

// GetOrCompute 三级取样本明文：内存 → 磁盘 → compute；singleflight 合并并发回源。
func (c *vmp4Cache) GetOrCompute(
	ctx context.Context,
	series, episode, track string, idx int,
	compute func() ([]byte, error),
) ([]byte, error) {
	key := c.memKey(series, episode, track, idx)
	dPath := c.diskPath(series, episode, track, idx)

	if data, ok := c.memGet(key); ok {
		return data, nil
	}

	// singleflight：已在飞则等待首个执行者的结果。
	if f, ok := c.inflight.Load(key); ok {
		fl := f.(*vmp4Flight)
		select {
		case <-fl.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if fl.err != nil {
			return nil, fl.err
		}
		c.memPut(key, fl.data)
		return fl.data, nil
	}

	fl := &vmp4Flight{done: make(chan struct{})}
	actual, loaded := c.inflight.LoadOrStore(key, fl)
	if loaded {
		fl = actual.(*vmp4Flight)
		select {
		case <-fl.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if fl.err != nil {
			return nil, fl.err
		}
		c.memPut(key, fl.data)
		return fl.data, nil
	}

	go func() {
		defer func() {
			close(fl.done)
			c.inflight.Delete(key)
		}()
		// 磁盘命中则直接回填内存。
		if data, ok := c.diskGet(dPath); ok {
			fl.data = data
			c.memPut(key, data)
			return
		}
		data, err := compute()
		if err != nil {
			fl.err = err
			return
		}
		// 落盘失败不阻断播放：内存仍保留本次结果。
		_ = c.diskPut(dPath, data)
		c.memPut(key, data)
		fl.data = data
	}()

	select {
	case <-fl.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return fl.data, fl.err
}

type diskItem struct {
	path    string
	size    int64
	modTime time.Time
}

// Clear 清空内存缓存（磁盘文件由调用方整目录删除）。
func (c *vmp4Cache) Clear() {
	c.mu.Lock()
	c.mem = make(map[string]*vmp4MemEntry)
	c.lru = list.New()
	c.memBytes = 0
	c.mu.Unlock()
}

// evictDisk 按磁盘 LRU（最旧 mtime 优先）淘汰 .bin 样本文件，回落到磁盘水位线。
func (c *vmp4Cache) evictDisk() {
	if c.diskMax <= 0 {
		return
	}
	var items []diskItem
	var total int64
	_ = filepath.Walk(c.root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || !strings.HasSuffix(info.Name(), ".bin") {
			return nil
		}
		items = append(items, diskItem{path: p, size: info.Size(), modTime: info.ModTime()})
		total += info.Size()
		return nil
	})
	if total <= c.diskMax {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].modTime.Before(items[j].modTime) })
	limit := c.diskMax * vmp4MemWatermark / 100
	for _, it := range items {
		if total <= limit {
			break
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
		}
	}
}

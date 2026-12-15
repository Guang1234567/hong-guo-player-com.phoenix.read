package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vff"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse/dual_buf_global"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse/dual_buf_global_go"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse/dual_buf_offset"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse/single_buf_global"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse/single_buf_offset"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vmp4"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/parallel"
	"github.com/beilunyang/openhongguo/sdk"
	"github.com/beilunyang/openhongguo/sdk/model"
)

// StreamOption describes one playable quality exposed to the web frontend.
// DirectURL/BackupURL/AudioURL/KeyHex allow the browser to fetch directly from
// upstream CDN (CORS *) and decrypt locally via WebCrypto/MSE with zero server bandwidth.
type StreamOption struct {
	Token          string `json:"token"`
	Definition     string `json:"definition"`
	Quality        string `json:"quality,omitempty"`
	Codec          string `json:"codec,omitempty"`
	Width          int    `json:"width,omitempty"`
	Height         int    `json:"height,omitempty"`
	Bitrate        int64  `json:"bitrate,omitempty"`
	Size           int64  `json:"size,omitempty"`
	Protected      bool   `json:"protected"`
	ProxySupported bool   `json:"proxy_supported"`
	HasAudio       bool   `json:"has_separate_audio,omitempty"`
	DirectURL      string `json:"direct_url,omitempty"`
	BackupURL      string `json:"backup_url,omitempty"`
	AudioURL       string `json:"audio_url,omitempty"`
	KeyHex         string `json:"key_hex,omitempty"`
	PlayURL        string `json:"play_url"`
	DownloadURL    string `json:"download_url"`
	// MSEURL 是专供前端 MediaSource 逐段 appendBuffer 的代理流地址；与
	// PlayURL（原生 <video>.src 直喂）、DownloadURL（整集下载）相互独立。
	MSEURL string `json:"mse_url,omitempty"`
	// VMP4URL 是方案 B 虚拟可寻址 MP4 地址：后端按需回源解密样本，对外伪装成
	// 完整明文渐进 MP4，原生 <video>.src 直喂即可解码并支持原生拖动进度条。
	VMP4URL string `json:"vmp4_url,omitempty"`
	// VFFURL 是 ffmpeg 库路线（vff）代理地址：库内解密 + 库内 remux 成 fMP4 流，
	// 与 vmp4 并行可切换；原生 <video>.src 直喂。
	VFFURL string `json:"vff_url,omitempty"`
	// VffMseURL 是 vffmse 路线基础地址：后端 libavformat demux，按需 seek 读出
	// fMP4 分片，前端 MSE appendBuffer；与 vmp4/vff 同级并行可切换。两入口挂在此
	// token 下：<VffMseURL>/init、<VffMseURL>/play（seek_tick 刻度锚点 / seek_pts 秒）。
	VffMseURL string `json:"vffmse_url,omitempty"`
}

// PlaybackInfo is returned to the frontend for one episode.
type PlaybackInfo struct {
	EpisodeID       string         `json:"episode_id"`
	VideoID         string         `json:"video_id,omitempty"`
	DurationSeconds int            `json:"duration_seconds,omitempty"`
	ExpiresAt       int64          `json:"expires_at,omitempty"`
	Protected       bool           `json:"protected"`
	FFmpegAvailable bool           `json:"ffmpeg_available"`
	VFFAvailable    bool           `json:"vff_available"`
	VffMseAvailable bool          `json:"vffmse_available"`
	DefaultToken    string         `json:"default_token,omitempty"`
	Streams         []StreamOption `json:"streams"`
}

type streamEntry struct {
	token      string
	seriesID   string // 剧集 id（路由 series 参数透传；兜底用 video_id）
	episodeID  string
	definition string
	codec      string
	url        string
	backupURL  string
	audioURL   string
	keyHex     string
	protected  bool
	expiresAt  time.Time
	createdAt  time.Time
}

type playbackCacheEntry struct {
	info      *PlaybackInfo
	expiresAt time.Time
}

type inflightJob struct {
	done chan struct{}
	path string
	err  error
}

// Service manages playback resolution caching, transparent Range proxying,
// and on-demand lossless FFmpeg decryption for cenc-aes-ctr streams.
type Service struct {
	cacheDir      string
	maxCacheBytes int64
	ffmpegPath    string
	httpClient    *http.Client
	logger        *log.Logger

	mu            sync.RWMutex
	tokens        map[string]*streamEntry
	playbackCache map[string]*playbackCacheEntry

	inflightMu sync.Mutex
	inflight   map[string]*inflightJob

	decryptSem *parallel.Semaphore
	imgSem     *parallel.Semaphore

	// clearInflight 缓存整集明文渐进 MP4 解密落盘的单飞通道，key 为 cacheKey。
	clearInflight sync.Map
	// parsed 缓存已解析的明文 MP4 样本表，key 为 cacheKey；命中时按文件大小失效。
	parsed sync.Map

	// moovParsed 缓存按需回源 moov 解析出的样本表（不落整集），key 为 cacheKey。
	moovParsed sync.Map
	// decryptors 按 keyHex 缓存 CENC-AES-CTR 解密器。
	decryptors sync.Map

	// vmp4 方案 B「虚拟可寻址 MP4」管理器：样本明文缓存、虚拟会话、回源限流与簇单飞，
	// 内部状态全部收敛到 vmp4 子包，Service 仅作为其 Backend 适配层。
	vmp4 *vmp4.Manager

	// vff ffmpeg 库路线管理器：复用 Demuxer 长连接 + 库内 remux 成 fMP4 流，
	// 与 vmp4 并行可切换；内部状态收敛到 vff 子包。
	vff *vff.Manager

	// vffmse 路线管理器：libavformat demux + 关键帧分段 fMP4，前端 MSE 消费；
	// 与 vmp4/vff 同级并行；段表元数据缓存收敛到 vffmse 子包。
	vffmse *vffmse.Manager
	// vffmse 全局连续轴子包：复用父包封装内核/喂片/seek 契约，分片 tfdt 回写整集绝对位置。
	vffSingleGlobal *single_buf_global.Manager
	vffDualGlobal   *dual_buf_global.Manager
	// vffDualGlobalGo 双 SB 全局轴纯 Golang 通路：静态表定位 + 按需 Range 回源解密 + 纯 Go
	// 组 fMP4，不依赖 ffmpeg 库/进程；与 vffDualGlobal 出口契约一致、并行可切换。
	vffDualGlobalGo *dual_buf_global_go.Manager
	// vffmse 旧通路（片内归零 + 前端 offset 拼轴）子包：同样复用父包封装内核/喂片/seek 契约。
	vffSingleOffset *single_buf_offset.Manager
	vffDualOffset   *dual_buf_offset.Manager
}

// Config configures the media proxy/decrypt service.
type Config struct {
	CacheDir      string
	MaxCacheMB    int64
	FFmpegPath    string
	MaxConcurrent int
	Logger        *log.Logger
}

// NewService creates a new media service.
func NewService(cfg Config) (*Service, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = log.Default()
	}

	if cfg.CacheDir == "" {
		cfg.CacheDir = filepath.Join(os.TempDir(), "hong-guo-player-cache")
	}
	if err := os.MkdirAll(cfg.CacheDir, 0o755); err != nil {
		return nil, fmt.Errorf("create media cache dir: %w", err)
	}
	if cfg.MaxCacheMB <= 0 {
		cfg.MaxCacheMB = 512
	}
	if cfg.MaxConcurrent <= 0 {
		cfg.MaxConcurrent = 4
	}

	ffmpegPath := strings.TrimSpace(cfg.FFmpegPath)
	logger.Printf("$env:HGPP_FFMPEG_PATH == '%s'", ffmpegPath)
	if ffmpegPath == "" || func() bool { _, err := os.Stat(ffmpegPath); return os.IsNotExist(err) }() {
		if p, err := exec.LookPath("ffmpeg"); err == nil {
			logger.Printf("ffmpeg found in $env:PATH : %s", p)
			ffmpegPath = p
		} else if p := findFFmpegInExpandedPATH(); p != "" {
			logger.Printf("ffmpeg found in expanded PATH : %s", p)
			ffmpegPath = p
		} else {
			logger.Printf("ffmpeg not found in $env:PATH !")
			// $env:HGPP_FFMPEG_PATH = "随便写,如 789"
			// 此时需要把 ffmpegPath = 置空字符串，表示未找到 ffmpeg
			ffmpegPath = ""
			//return nil, fmt.Errorf("ffmpeg not found")
		}
	}

	logger.Printf("final ffmpeg : %s", ffmpegPath)

	s := &Service{
		cacheDir:      cfg.CacheDir,
		maxCacheBytes: cfg.MaxCacheMB * 1024 * 1024,
		ffmpegPath:    ffmpegPath,
		httpClient: &http.Client{
			Timeout: 0,
			Transport: &http.Transport{
				ResponseHeaderTimeout: 25 * time.Second,
				MaxIdleConns:          32,
				IdleConnTimeout:       60 * time.Second,
			},
		},
		logger:        logger,
		tokens:        make(map[string]*streamEntry),
		playbackCache: make(map[string]*playbackCacheEntry),
		inflight:      make(map[string]*inflightJob),
		decryptSem:    parallel.NewSemaphore(cfg.MaxConcurrent),
		imgSem:        parallel.NewSemaphore(8),
	}

	s.vmp4 = vmp4.NewManager(s, filepath.Join(cfg.CacheDir, "vmp4", "cache"), cfg.MaxCacheMB*1024*1024)
	s.vff = vff.NewManager(s, vffDllDir(ffmpegPath))
	logger.Printf("vff dll dir : %s", s.vff.DllDir())
	s.vffmse = vffmse.NewManager(s, vffDllDir(ffmpegPath))
	s.vffSingleGlobal = single_buf_global.NewManager(s.vffmse)
	s.vffDualGlobal = dual_buf_global.NewManager(s.vffmse)
	s.vffDualGlobalGo = dual_buf_global_go.NewManager(dggBackend{svc: s})
	s.vffSingleOffset = single_buf_offset.NewManager(s.vffmse)
	s.vffDualOffset = dual_buf_offset.NewManager(s.vffmse)

	go s.cleanupLoop()
	return s, nil
}

// FFmpegAvailable reports whether ffmpeg was found for decrypting protected episodes.
func (s *Service) FFmpegAvailable() bool {
	return s.ffmpegPath != ""
}

// vffDllDir 推导 ffmpeg 共享库 dll 目录。优先级：
//
//  1. 环境变量 HGPP_FFMPEG_DLL_DIR（调试 / 自定义布局覆盖）；
//  2. 随程序打包的内置 lib 目录（<exe 旁 | <exe 上级 | 工作目录>/lib/ffmpeg/9.1.0/windows-x64）；
//  3. 机器上其它 ffmpeg 发行版探测：选中的 exe 目录布局 + PATH 各目录套布局。
//
// 机器上可能并存多个发行版（Scoop 静态编译无 dll、mise 动态库 dll 与 exe 分处
// .mise-bins 与 Library\bin），选中的 exe 未必带 dll，因此末档再遍历 PATH 探测；
// 探测到 avformat-*.dll 才返回该目录，推不到返回空，由 vff 绑定回退系统搜索路径。
func vffDllDir(ffmpegPath string) string {
	// 显式环境变量优先覆盖（非标准布局 / 调试用）。
	if d := strings.TrimSpace(os.Getenv("HGPP_FFMPEG_DLL_DIR")); d != "" {
		if dirHasAVFormat(d) {
			return d
		}
	}

	// 内置随包 lib 目录优先：开发态 exe 在 bin/、项目根在上一级；发布态 exe 与 lib 同级。
	for _, p := range builtinLibCandidates() {
		if dirHasAVFormat(p) {
			return p
		}
	}

	var candidates []string
	// addLayout 把某 bin 目录下常见的 dll 布局候选收入列表。
	addLayout := func(dir string) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			return
		}
		candidates = append(candidates,
			dir,
			filepath.Join(dir, "..", ".mise-bins"),
			filepath.Join(filepath.Dir(dir), ".mise-bins"),
			filepath.Join(dir, "..", "Library", "bin"),
		)
		// mise 布局：shim 在 <mise>/shims，真实 install 在 <mise>/installs/ffmpeg/<ver>/；
		// dll 落 <ver>/.mise-bins，exe 落 <ver>/Library/bin。从 shim 目录反推 installs。
		if filepath.Base(dir) == "shims" {
			base := filepath.Dir(dir)
			if matches, err := filepath.Glob(filepath.Join(base, "installs", "ffmpeg", "*", ".mise-bins")); err == nil {
				candidates = append(candidates, matches...)
			}
			if matches, err := filepath.Glob(filepath.Join(base, "installs", "ffmpeg", "*", "Library", "bin")); err == nil {
				candidates = append(candidates, matches...)
			}
		}
	}

	if ffmpegPath != "" {
		addLayout(filepath.Dir(ffmpegPath))
	}
	// 兜底：遍历 PATH 中所有目录，可能另有带 dll 的 ffmpeg 发行版（如 mise shims）。
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		addLayout(dir)
	}

	seen := map[string]bool{}
	for _, p := range candidates {
		abs, err := filepath.Abs(p)
		if err != nil || seen[abs] {
			continue
		}
		seen[abs] = true
		if dirHasAVFormat(abs) {
			return abs
		}
	}
	return ""
}

// vffLibRel 是随程序打包的 ffmpeg 共享库相对目录（相对 exe 所在目录或项目根）。
// 升级 ffmpeg 大版本时，目录名与 vff 包内 avformat/avcodec/avutil 版本后缀一并核对。
var vffLibRel = filepath.Join("lib", "ffmpeg", "9.1.0", "windows-x64")

// builtinLibCandidates 收集内置 lib 目录的可能基准：exe 同级、exe 上级（bin/ 开发态）、
// 当前工作目录（从项目根直接运行时）。
func builtinLibCandidates() []string {
	var out []string
	add := func(base string) {
		base = strings.TrimSpace(base)
		if base == "" {
			return
		}
		out = append(out, filepath.Join(base, vffLibRel))
	}
	if exe, err := os.Executable(); err == nil {
		add(filepath.Dir(exe))
		add(filepath.Dir(filepath.Dir(exe)))
	}
	if wd, err := os.Getwd(); err == nil {
		add(wd)
	}
	return out
}

// dirHasAVFormat 判断目录内是否存在 avformat-*.dll（作为 ffmpeg dll 目录的判据）。
func dirHasAVFormat(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, "avformat-") && strings.HasSuffix(name, ".dll") {
			return true
		}
	}
	return false
}

// CacheStats returns current cached file count and total bytes.
func (s *Service) CacheStats() (files int, totalBytes int64) {
	entries, err := os.ReadDir(s.cacheDir)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".mp4") {
			continue
		}
		if info, err := e.Info(); err == nil {
			files++
			totalBytes += info.Size()
		}
	}
	return files, totalBytes
}

// ClearCache removes all decrypted cache files and resets playback metadata cache.
func (s *Service) ClearCache() error {
	s.mu.Lock()
	s.playbackCache = make(map[string]*playbackCacheEntry)
	s.mu.Unlock()

	if s.vmp4 != nil {
		s.vmp4.ClearCache()
		_ = os.RemoveAll(filepath.Join(s.cacheDir, "vmp4", "cache"))
	}
	if s.vff != nil {
		s.vff.CloseAll()
	}
	if s.vffmse != nil {
		s.vffmse.CloseAll()
	}

	entries, err := os.ReadDir(s.cacheDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !e.IsDir() {
			_ = os.Remove(filepath.Join(s.cacheDir, e.Name()))
		}
	}
	return nil
}

// Resolve resolves playback info for an episode and registers short-lived stream tokens.
// seriesID 为前端路由携带的剧集 id（用于方案 B 磁盘缓存归拢目录）；为空时回退 video_id。
func (s *Service) Resolve(ctx context.Context, client *sdk.Client, episodeID, seriesID string, forceRefresh bool) (*PlaybackInfo, error) {
	now := time.Now()
	if !forceRefresh {
		s.mu.RLock()
		if cached, ok := s.playbackCache[episodeID]; ok && now.Before(cached.expiresAt) {
			info := cached.info
			s.mu.RUnlock()
			return info, nil
		}
		s.mu.RUnlock()
	}

	pb, err := client.ResolvePlayback(ctx, episodeID, sdk.PlaybackOptions{})
	var keyHex string
	if errors.Is(err, sdk.ErrDRMProtected) && pb != nil {
		key, kerr := sdk.ContentKey(pb)
		if kerr != nil {
			return nil, fmt.Errorf("derive content key: %w", kerr)
		}
		keyHex = key.Hex
		err = nil
	}
	if err != nil {
		return nil, err
	}
	if pb == nil || len(pb.Streams) == 0 {
		return nil, sdk.ErrContentUnavailable
	}

	// Keep playable streams sorted from highest to lowest resolution/bitrate.
	usable := make([]model.Stream, 0, len(pb.Streams))
	for _, st := range pb.Streams {
		if strings.TrimSpace(st.URL) != "" {
			usable = append(usable, st)
		}
	}
	if len(usable) == 0 {
		return nil, sdk.ErrContentUnavailable
	}
	sort.SliceStable(usable, func(i, j int) bool {
		hi, hj := streamRank(usable[i]), streamRank(usable[j])
		if hi != hj {
			return hi > hj
		}
		// Prefer H.264/avc over HEVC when resolutions match for broader browser compatibility
		ci, cj := codecPreference(usable[i].Codec), codecPreference(usable[j].Codec)
		if ci != cj {
			return ci > cj
		}
		return usable[i].Bitrate > usable[j].Bitrate
	})

	exp := now.Add(25 * time.Minute)
	if pb.ExpiresAt > 0 {
		upstreamExp := time.Unix(pb.ExpiresAt, 0).Add(-90 * time.Second)
		if upstreamExp.After(now.Add(2*time.Minute)) && upstreamExp.Before(exp) {
			exp = upstreamExp
		}
	}

	series := strings.TrimSpace(seriesID)
	if series == "" {
		series = pb.VideoID
	}

	options := make([]StreamOption, 0, len(usable))
	entries := make([]*streamEntry, 0, len(usable))
	// vff 库绑定就绪才下发 vff_url；不可用时前端回退 vmp4 纯 Go 路线。
	vffOk := s.vff != nil && s.vff.Available()
	// vffmse 复用同一套 ffmpeg dll 绑定，可用性与 vff 同根；独立判定以便未来解耦。
	vffMseOk := s.vffmse != nil && s.vffmse.Available()
	for _, st := range usable {
		tok := randomToken()
		def := st.Definition
		if def == "" {
			if st.Height > 0 {
				def = fmt.Sprintf("%dp", st.Height)
			} else if st.Quality != "" {
				def = st.Quality
			} else {
				def = "默认"
			}
		}
		protected := st.Protected || (pb.Protected && keyHex != "")
		entry := &streamEntry{
			token:      tok,
			seriesID:   series,
			episodeID:  episodeID,
			definition: def,
			codec:      st.Codec,
			url:        st.URL,
			backupURL:  st.BackupURL,
			audioURL:   pb.AudioURL,
			keyHex:     keyHex,
			protected:  protected,
			expiresAt:  exp,
			createdAt:  now,
		}
		entries = append(entries, entry)
		vmp4URL := ""
		vffURL := ""
		vffMseURL := ""
		if pb.AudioURL == "" {
			vmp4URL = "/api/vmp4/play/" + tok
			if vffOk {
				vffURL = "/api/vff/play/" + tok
			}
			if vffMseOk {
				vffMseURL = "/api/vffmse/" + tok
			}
		}
		options = append(options, StreamOption{
			Token:          tok,
			Definition:     def,
			Quality:        st.Quality,
			Codec:          st.Codec,
			Width:          st.Width,
			Height:         st.Height,
			Bitrate:        st.Bitrate,
			Size:           st.Size,
			Protected:      protected,
			ProxySupported: !isUnsupportedCodec(st.Codec),
			HasAudio:       pb.AudioURL != "",
			DirectURL:      st.URL,
			BackupURL:      st.BackupURL,
			AudioURL:       pb.AudioURL,
			KeyHex:         keyHex,
			PlayURL:        "/api/stream/" + tok,
			DownloadURL:    "/api/stream/" + tok + "?download=1",
			MSEURL:         "/api/mse/" + tok,
			VMP4URL:        vmp4URL,
			VFFURL:         vffURL,
			VffMseURL:      vffMseURL,
		})
	}

	defaultToken := options[0].Token
	for _, opt := range options {
		if opt.ProxySupported {
			defaultToken = opt.Token
			break
		}
	}
	info := &PlaybackInfo{
		EpisodeID:       pb.EpisodeID,
		VideoID:         pb.VideoID,
		DurationSeconds: pb.DurationSeconds,
		ExpiresAt:       pb.ExpiresAt,
		Protected:       pb.Protected,
		FFmpegAvailable: s.FFmpegAvailable(),
		VFFAvailable:     vffOk,
		VffMseAvailable: vffMseOk,
		DefaultToken:    defaultToken,
		Streams:         options,
	}

	s.mu.Lock()
	for _, e := range entries {
		s.tokens[e.token] = e
	}
	s.playbackCache[episodeID] = &playbackCacheEntry{
		info:      info,
		expiresAt: exp,
	}
	s.mu.Unlock()

	return info, nil
}

// ServeStream serves either a proxied clear stream or an FFmpeg-decrypted MP4.
// Cached files are served with full HTTP Range support; uncached protected streams
// are streamed immediately as fragmented MP4 so playback starts in ~1 second
// instead of waiting for the entire episode to finish downloading from a paced CDN.
func (s *Service) ServeStream(w http.ResponseWriter, r *http.Request, token string) {
	s.mu.RLock()
	entry, ok := s.tokens[token]
	s.mu.RUnlock()
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}

	download := r.URL.Query().Get("download") == "1"
	filename := sanitizeFilename(r.URL.Query().Get("name"))
	if filename == "" {
		filename = fmt.Sprintf("episode_%s_%s.mp4", entry.episodeID, entry.definition)
	} else if !strings.HasSuffix(strings.ToLower(filename), ".mp4") {
		filename += ".mp4"
	}

	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持播放，请切换其他清晰度", http.StatusNotImplemented)
		return
	}

	needsFFmpeg := (entry.protected && entry.keyHex != "") || entry.audioURL != ""
	if !needsFFmpeg {
		s.proxyClearStream(w, r, entry, download, filename)
		return
	}

	if !s.FFmpegAvailable() {
		http.Error(w, "ffmpeg is required on the server to play encrypted episodes", http.StatusServiceUnavailable)
		return
	}

	// Fast path: if already cached on disk, serve directly with native Range seeking.
	cacheKey := cacheFileKey(entry)
	finalPath := filepath.Join(s.cacheDir, cacheKey+".mp4")
	startSec := 0.0
	if rawStart := strings.TrimSpace(r.URL.Query().Get("start")); rawStart != "" {
		if v, err := strconv.ParseFloat(rawStart, 64); err == nil && v > 0 {
			startSec = v
		}
	}
	if startSec == 0 {
		if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
			s.serveCachedFile(w, r, finalPath, filename, download)
			return
		}
	}

	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "none")
		w.WriteHeader(http.StatusOK)
		return
	}

	// Stream immediately as fragmented MP4 (near-instant start even on rate-limited CDNs)
	// while opportunistically teeing a complete un-interrupted playback (from start=0) to disk cache.
	s.streamDecryptedLive(w, r, entry, finalPath, filename, download, startSec)
}

// ServeMSEStream 是专供前端 MediaSource（MSE）逐段 appendBuffer 的代理入口。
// 它与 ServeStream 共用同一份 token 校验、缓存与 ffmpeg 直播转封装逻辑，但永远以
// download=false 输出，不写 Content-Disposition，也不兼容整集下载；下载仍走
// ServeStream 的 ?download=1，两条链路互不影响。
func (s *Service) ServeMSEStream(w http.ResponseWriter, r *http.Request, token string) {
	s.mu.RLock()
	entry, ok := s.tokens[token]
	s.mu.RUnlock()
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}

	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持播放，请切换其他清晰度", http.StatusNotImplemented)
		return
	}

	needsFFmpeg := (entry.protected && entry.keyHex != "") || entry.audioURL != ""
	if !needsFFmpeg {
		s.proxyClearStream(w, r, entry, false, "")
		return
	}
	if !s.FFmpegAvailable() {
		http.Error(w, "ffmpeg is required on the server to play encrypted episodes", http.StatusServiceUnavailable)
		return
	}

	filename := fmt.Sprintf("episode_%s_%s.mp4", entry.episodeID, entry.definition)
	cacheKey := cacheFileKey(entry)
	finalPath := filepath.Join(s.cacheDir, cacheKey+".mp4")
	startSec := 0.0
	if rawStart := strings.TrimSpace(r.URL.Query().Get("start")); rawStart != "" {
		if v, err := strconv.ParseFloat(rawStart, 64); err == nil && v > 0 {
			startSec = v
		}
	}
	if startSec == 0 {
		if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
			s.serveCachedFile(w, r, finalPath, filename, false)
			return
		}
	}

	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "none")
		w.WriteHeader(http.StatusOK)
		return
	}

	// 输出仍是分片 MP4（fMP4），供前端 MSE 逐段追加；缓存回填逻辑与直播代理一致。
	s.streamDecryptedLive(w, r, entry, finalPath, filename, false, startSec)
}

func (s *Service) lookupEntry(token string) (*streamEntry, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.tokens[token]
	return entry, ok
}

// clearCachePath 返回整集明文渐进 MP4 缓存路径（供 Go 解析样本表切双轨 fMP4）。
func (s *Service) clearCachePath(entry *streamEntry) string {
	return filepath.Join(s.cacheDir, cacheFileKey(entry)+".clear.mp4")
}

// ensureClearFile 单飞 + 限流地用 ffmpeg 解密出整集明文渐进 MP4 并落盘。
// 解密/转封装在后端完成；Go 侧只负责后续样本表解析与双轨组包。
func (s *Service) ensureClearFile(ctx context.Context, entry *streamEntry) (string, error) {
	path := s.clearCachePath(entry)
	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		return path, nil
	}
	if s.ffmpegPath == "" {
		return "", errors.New("ffmpeg unavailable")
	}

	key := cacheFileKey(entry)
	if inflight, loaded := s.clearInflight.Load(key); loaded {
		<-inflight.(chan struct{})
		if info, err := os.Stat(path); err == nil && info.Size() > 0 {
			return path, nil
		}
		return "", errors.New("clear file unavailable")
	}
	ch := make(chan struct{})
	s.clearInflight.Store(key, ch)
	defer func() { close(ch); s.clearInflight.Delete(key) }()

	if err := s.decryptSem.Acquire(ctx); err != nil {
		return "", err
	}
	defer s.decryptSem.Release()

	if info, err := os.Stat(path); err == nil && info.Size() > 0 {
		return path, nil
	}

	decCtx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if err := s.runFFmpegClear(decCtx, entry, path); err != nil {
		return "", err
	}
	go s.evictCacheIfNeeded()
	return path, nil
}

// runFFmpegClear 调 ffmpeg 解密并以 -c copy +faststart 输出明文渐进 MP4（含完整 stbl 样本表）。
func (s *Service) runFFmpegClear(ctx context.Context, entry *streamEntry, finalPath string) error {
	urls := []string{entry.url}
	if entry.backupURL != "" && entry.backupURL != entry.url {
		urls = append(urls, entry.backupURL)
	}
	var lastErr error
	for _, src := range urls {
		tmpPath := finalPath + "." + randomToken()[:8] + ".tmp.mp4"
		args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-tls_verify", "0"}
		if entry.protected && entry.keyHex != "" {
			args = append(args, "-decryption_key", entry.keyHex)
		}
		args = append(args, "-i", src)
		if entry.audioURL != "" {
			if entry.protected && entry.keyHex != "" {
				args = append(args, "-decryption_key", entry.keyHex)
			}
			args = append(args, "-i", entry.audioURL, "-map", "0:v:0", "-map", "1:a:0")
		} else {
			args = append(args, "-map", "0")
		}
		args = append(args, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", tmpPath)

		cmd := newFFmpegCommand(ctx, s.ffmpegPath, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			_ = os.Remove(tmpPath)
			lastErr = errors.New(strings.TrimSpace(stderr.String()))
			continue
		}
		if err := os.Rename(tmpPath, finalPath); err != nil {
			_ = os.Remove(tmpPath)
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

type parsedCacheEntry struct {
	mp4  *ParsedMp4
	path string
	size int64
}

// getParsed 确保明文缓存就绪并返回解析后的样本表；失败 ok=false（端点回退整条直播流）。
func (s *Service) getParsed(entry *streamEntry) (*ParsedMp4, string, bool) {
	path, err := s.ensureClearFile(context.Background(), entry)
	if err != nil || path == "" {
		return nil, "", false
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 {
		return nil, "", false
	}
	key := cacheFileKey(entry)
	if cached, ok := s.parsed.Load(key); ok {
		pe := cached.(*parsedCacheEntry)
		if pe.path == path && pe.size == info.Size() {
			return pe.mp4, path, true
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, "", false
	}
	m, err := ParseMoov(b)
	if err != nil {
		return nil, "", false
	}
	s.parsed.Store(key, &parsedCacheEntry{mp4: m, path: path, size: info.Size()})
	return m, path, true
}

type fragMeta struct {
	Index    int     `json:"index"`
	StartSec float64 `json:"start_sec"`
	EndSec   float64 `json:"end_sec"`
	Size     int64   `json:"size"`
}

func segRange(t *ParsedTrack, seg GopSegment, audio bool) (int, int) {
	if audio {
		return seg.AudioStart, seg.AudioEnd
	}
	return seg.VideoStart, seg.VideoEnd
}

func roundSec(v float64) float64 { return float64(int(v*100+0.5)) / 100 }

// segmentFragMeta 计算某轨在各 GOP 段的清单元数据。
func segmentFragMeta(t *ParsedTrack, segs []GopSegment, audio bool) []fragMeta {
	metas := make([]fragMeta, 0, len(segs))
	for _, seg := range segs {
		start, end := segRange(t, seg, audio)
		var size int64
		for i := start; i < end; i++ {
			size += int64(t.Samples[i].Size)
		}
		metas = append(metas, fragMeta{
			Index:    seg.Index,
			StartSec: roundSec(seg.StartSec),
			EndSec:   roundSec(seg.EndSec),
			Size:     size,
		})
	}
	return metas
}

// readSegmentPayloads 从明文文件一次读出某轨某段覆盖区间，按样本切出 payload。
func readSegmentPayloads(f *os.File, t *ParsedTrack, seg GopSegment, audio bool) ([][]byte, []Mp4Sample, error) {
	start, end := segRange(t, seg, audio)
	if end <= start {
		return nil, nil, nil
	}
	samples := t.Samples[start:end]
	minOff := samples[0].Offset
	maxOff := samples[0].Offset + uint64(samples[0].Size)
	for _, smp := range samples[1:] {
		if smp.Offset < minOff {
			minOff = smp.Offset
		}
		if off := smp.Offset + uint64(smp.Size); off > maxOff {
			maxOff = off
		}
	}
	buf := make([]byte, maxOff-minOff)
	if _, err := f.Seek(int64(minOff), io.SeekStart); err != nil {
		return nil, nil, err
	}
	if _, err := io.ReadFull(f, buf); err != nil {
		return nil, nil, err
	}
	payloads := make([][]byte, len(samples))
	for i, smp := range samples {
		off := smp.Offset - minOff
		payloads[i] = buf[off : off+uint64(smp.Size)]
	}
	return payloads, samples, nil
}

// sliceSampleRange 按实际 Range 起始偏移从回源缓冲中切出单个样本；越界直接报错，避免静默截断出垃圾数据。
func sliceSampleRange(raw []byte, baseStart, offset, size uint64) ([]byte, error) {
	rel := offset - baseStart
	if size == 0 || rel < 0 || rel+size > uint64(len(raw)) {
		return nil, errors.New("sample out of range")
	}
	return raw[rel : rel+size], nil
}

// decryptorFor 按 keyHex 复用 CENC 解密器；keyHex 为空时返回 nil（不加密）。
func (s *Service) decryptorFor(keyHex string) (*cencDecryptor, error) {
	if keyHex == "" {
		return nil, nil
	}
	if v, ok := s.decryptors.Load(keyHex); ok {
		return v.(*cencDecryptor), nil
	}
	d, err := newCencDecryptor(keyHex)
	if err != nil {
		return nil, err
	}
	s.decryptors.Store(keyHex, d)
	return d, nil
}

// loadParsedMoov 按需回源拉取首部 moov 并解析样本表（不下载整集、不落盘），结果按 entry 缓存。
func (s *Service) loadParsedMoov(ctx context.Context, entry *streamEntry) (*ParsedMp4, error) {
	key := cacheFileKey(entry)
	if v, ok := s.moovParsed.Load(key); ok {
		return v.(*ParsedMp4), nil
	}
	prefix, _, err := s.fetchSourceRange(ctx, entry, 0, 524287)
	if err != nil {
		return nil, err
	}
	moovStart, moovSize, ok := locateMoov(prefix)
	if !ok {
		return nil, errors.New("moov atom not at file start")
	}
	moovBuf := prefix
	if moovStart+moovSize > uint64(len(prefix)) {
		rest, _, err := s.fetchSourceRange(ctx, entry, int64(len(prefix)), int64(moovStart+moovSize-1))
		if err != nil {
			return nil, err
		}
		combined := make([]byte, len(prefix)+len(rest))
		copy(combined, prefix)
		copy(combined[len(prefix):], rest)
		moovBuf = combined
	}
	// 只保留到 moov 末尾，避免后续被截断的 mdat 盒干扰解析。
	moovBuf = moovBuf[:moovStart+moovSize]
	parsed, err := ParseMoov(moovBuf)
	if err != nil {
		return nil, err
	}
	s.moovParsed.Store(key, parsed)
	return parsed, nil
}

func writeMSEJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// ServeMSEManifest 返回 Go 解析样本表得到的视频 / 音频双轨 GOP 分片清单；
// 明文缓存未就绪或解析失败时回退整条直播流（streaming:true）。
func (s *Service) ServeMSEManifest(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}
	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持播放", http.StatusNotImplemented)
		return
	}
	// 独立音轨仍走旧 ffmpeg 直喂兜底，不进入按需解密 MSE 链路。
	if entry.audioURL != "" {
		writeMSEJSON(w, http.StatusOK, map[string]any{"streaming": true})
		return
	}

	m, err := s.loadParsedMoov(r.Context(), entry)
	if err != nil {
		writeMSEJSON(w, http.StatusOK, map[string]any{"streaming": true})
		return
	}

	resp := map[string]any{
		"streaming":    false,
		"duration_sec": roundSec(m.DurationSec),
		"video":        map[string]any{"fragments": segmentFragMeta(m.VideoTrack, m.Segments, false)},
		"audio":        nil,
	}
	if m.AudioTrack != nil {
		resp["audio"] = map[string]any{"fragments": segmentFragMeta(m.AudioTrack, m.Segments, true)}
	}
	writeMSEJSON(w, http.StatusOK, resp)
}

// ServeMSEInit 返回指定轨道的 fMP4 初始化段（ftyp+moov），先于分片追加给对应 SourceBuffer。
// 查询参数 track=video（默认）|audio。
func (s *Service) ServeMSEInit(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}
	audio := r.URL.Query().Get("track") == "audio"

	m, err := s.loadParsedMoov(r.Context(), entry)
	if err != nil {
		http.Error(w, "moov unavailable", http.StatusNotFound)
		return
	}
	var t *ParsedTrack
	if audio {
		t = m.AudioTrack
	} else {
		t = m.VideoTrack
	}
	if t == nil {
		http.Error(w, "track unavailable", http.StatusNotFound)
		return
	}
	writeMSEBytes(w, t.BuildInitSegment())
}

// ServeMSEFrag 返回指定轨道第 index 个 moof+mdat 分片。查询参数 track=video（默认）|audio。
func (s *Service) ServeMSEFrag(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}
	audio := r.URL.Query().Get("track") == "audio"
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil {
		http.Error(w, "invalid fragment index", http.StatusBadRequest)
		return
	}

	m, err := s.loadParsedMoov(r.Context(), entry)
	if err != nil {
		http.Error(w, "moov unavailable", http.StatusNotFound)
		return
	}
	var t *ParsedTrack
	if audio {
		t = m.AudioTrack
	} else {
		t = m.VideoTrack
	}
	if t == nil {
		http.Error(w, "track unavailable", http.StatusNotFound)
		return
	}
	if index < 0 || index >= len(m.Segments) {
		http.Error(w, "fragment out of range", http.StatusNotFound)
		return
	}
	seg := m.Segments[index]
	start, end := segRange(t, seg, audio)
	if end <= start {
		http.Error(w, "empty segment", http.StatusNotFound)
		return
	}
	samples := t.Samples[start:end]

	// 按该轨样本区间回源取密文，分轨请求，不合并双轨区间。
	var minOff, maxOff uint64
	minOff = samples[0].Offset
	for _, smp := range samples {
		if smp.Offset < minOff {
			minOff = smp.Offset
		}
		if off := smp.Offset + uint64(smp.Size); off > maxOff {
			maxOff = off
		}
	}
	raw, baseStart, err := s.fetchSourceRange(r.Context(), entry, int64(minOff), int64(maxOff-1))
	if err != nil {
		http.Error(w, "fetch segment failed", http.StatusBadGateway)
		return
	}

	dec, err := s.decryptorFor(entry.keyHex)
	if err != nil {
		http.Error(w, "decryptor unavailable", http.StatusInternalServerError)
		return
	}

	payloads := make([][]byte, len(samples))
	for i, smp := range samples {
		slice, err := sliceSampleRange(raw, uint64(baseStart), smp.Offset, uint64(smp.Size))
		if err != nil {
			http.Error(w, "sample out of range", http.StatusInternalServerError)
			return
		}
		if t.Encrypted && dec != nil && len(smp.IV) > 0 {
			plain, err := dec.decrypt(slice, smp.IV, smp.Subsamples)
			if err != nil {
				http.Error(w, "decrypt sample failed", http.StatusInternalServerError)
				return
			}
			payloads[i] = plain
		} else {
			payloads[i] = slice
		}
	}
	out := BuildMediaSegment(t.ID, uint32(index+1), samples, payloads)
	writeMSEBytes(w, out)
}

func writeMSEBytes(w http.ResponseWriter, body []byte) {
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	w.Header().Set("Content-Length", strconv.FormatInt(int64(len(body)), 10))
	_, _ = w.Write(body)
}

func (s *Service) serveCachedFile(w http.ResponseWriter, r *http.Request, filePath, filename string, download bool) {
	f, err := os.Open(filePath)
	if err != nil {
		http.Error(w, "cached stream unavailable", http.StatusInternalServerError)
		return
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		http.Error(w, "cached stream stat failed", http.StatusInternalServerError)
		return
	}
	now := time.Now()
	_ = os.Chtimes(filePath, now, now)

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=1800")
	if download {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(filename)))
	}
	http.ServeContent(w, r, filename, info.ModTime(), f)
}

func (s *Service) streamDecryptedLive(w http.ResponseWriter, r *http.Request, entry *streamEntry, finalPath, filename string, download bool, startSec float64) {
	urls := []string{entry.url}
	if entry.backupURL != "" && entry.backupURL != entry.url {
		urls = append(urls, entry.backupURL)
	}

	// If full decrypted file already exists on disk and caller asked for ?start=N,
	// seek locally in milliseconds rather than hitting upstream CDN again!
	localSource := ""
	if startSec > 0 {
		if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
			localSource = finalPath
		}
	}

	// Bind ffmpeg directly to the HTTP request context so switching episodes
	// kills the previous ffmpeg process immediately without wasting bandwidth.
	ctx := r.Context()

	sources := urls
	if localSource != "" {
		sources = []string{localSource}
	}

	var lastErr error
	for _, src := range sources {
		args := []string{
			"-hide_banner", "-loglevel", "error", "-nostdin",
		}
		if localSource == "" {
			args = append(args,
				"-rw_timeout", "15000000",
				"-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "2",
				// ffmpeg 自带 openssl CA 校验上游 CDN 证书链常失败，自用第三方播放器跳过校验。
				"-tls_verify", "0",
				"-user_agent", "Mozilla/5.0 (Linux; Android 14)",
			)
		}
		if startSec > 0 {
			args = append(args, "-ss", strconv.FormatFloat(startSec, 'f', 2, 64))
		}
		if localSource == "" && entry.protected && entry.keyHex != "" {
			args = append(args, "-decryption_key", entry.keyHex)
		}
		args = append(args, "-i", src)
		if localSource == "" && entry.audioURL != "" {
			if startSec > 0 {
				args = append(args, "-ss", strconv.FormatFloat(startSec, 'f', 2, 64))
			}
			if entry.protected && entry.keyHex != "" {
				args = append(args, "-decryption_key", entry.keyHex)
			}
			args = append(args, "-i", entry.audioURL, "-map", "0:v:0", "-map", "1:a:0")
		} else {
			args = append(args, "-map", "0")
		}
		if startSec > 0 {
			args = append(args, "-avoid_negative_ts", "make_zero")
		}
		args = append(args,
			"-c", "copy",
			"-movflags", "frag_keyframe+empty_moov+default_base_moof",
			"-f", "mp4",
			"pipe:1",
		)

		cmd := newFFmpegCommand(ctx, s.ffmpegPath, args...)
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			lastErr = err
			continue
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr

		if err := cmd.Start(); err != nil {
			lastErr = err
			continue
		}

		// Read the first chunk before writing HTTP 200 so we can fall back to BackupURL on immediate failure.
		firstBuf := make([]byte, 32*1024)
		n, readErr := stdout.Read(firstBuf)
		if n == 0 && readErr != nil {
			_ = cmd.Wait()
			if ctx.Err() != nil {
				return
			}
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = readErr.Error()
			}
			lastErr = errors.New(msg)
			continue
		}

		// Only persist to full-episode cache when streaming cleanly from start=0.
		var tmpPath string
		var tmpFile *os.File
		if startSec == 0 && localSource == "" {
			tmpPath = finalPath + "." + randomToken()[:8] + ".tmp.mp4"
			tmpFile, _ = os.Create(tmpPath)
		}

		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "none")
		w.Header().Set("Cache-Control", "no-store")
		if download {
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(filename)))
		}
		w.WriteHeader(http.StatusOK)

		flusher, canFlush := w.(http.Flusher)

		writeChunk := func(chunk []byte) error {
			if tmpFile != nil {
				if _, werr := tmpFile.Write(chunk); werr != nil {
					_ = tmpFile.Close()
					_ = os.Remove(tmpPath)
					tmpFile = nil
				}
			}
			_, werr := w.Write(chunk)
			if canFlush {
				flusher.Flush()
			}
			return werr
		}

		aborted := false
		if err := writeChunk(firstBuf[:n]); err != nil {
			aborted = true
		}

		if !aborted {
			buf := make([]byte, 64*1024)
			for {
				nr, rerr := stdout.Read(buf)
				if nr > 0 {
					if werr := writeChunk(buf[:nr]); werr != nil {
						aborted = true
						break
					}
				}
				if rerr != nil {
					if rerr != io.EOF {
						aborted = true
					}
					break
				}
			}
		}

		if aborted && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		waitErr := cmd.Wait()
		if tmpFile != nil {
			_ = tmpFile.Close()
			if !aborted && waitErr == nil && ctx.Err() == nil {
				if err := os.Rename(tmpPath, finalPath); err != nil {
					_ = os.Remove(tmpPath)
				} else {
					go s.evictCacheIfNeeded()
				}
			} else {
				_ = os.Remove(tmpPath)
			}
		}
		return
	}

	if ctx.Err() == nil {
		s.logger.Printf("stream decrypt failed (episode=%s def=%s): %v", entry.episodeID, entry.definition, lastErr)
		http.Error(w, "failed to decrypt media stream: "+fmt.Sprint(lastErr), http.StatusBadGateway)
	}
}

func (s *Service) proxyClearStream(w http.ResponseWriter, r *http.Request, entry *streamEntry, download bool, filename string) {
	urls := []string{entry.url}
	if entry.backupURL != "" && entry.backupURL != entry.url {
		urls = append(urls, entry.backupURL)
	}

	var resp *http.Response
	var lastErr error
	for _, target := range urls {
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
		if err != nil {
			lastErr = err
			continue
		}
		if rng := r.Header.Get("Range"); rng != "" {
			req.Header.Set("Range", rng)
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36")
		res, err := s.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if res.StatusCode >= 200 && res.StatusCode < 300 {
			resp = res
			break
		}
		_ = res.Body.Close()
		lastErr = fmt.Errorf("upstream status %d", res.StatusCode)
	}
	if resp == nil {
		http.Error(w, fmt.Sprintf("upstream media unavailable: %v", lastErr), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	for _, hdr := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
		if v := resp.Header.Get(hdr); v != "" {
			w.Header().Set(hdr, v)
		}
	}
	if w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "video/mp4")
	}
	if download {
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename*=UTF-8''%s", url.PathEscape(filename)))
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (s *Service) ensureDecryptedFile(ctx context.Context, entry *streamEntry) (string, error) {
	cacheKey := cacheFileKey(entry)
	finalPath := filepath.Join(s.cacheDir, cacheKey+".mp4")

	if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
		return finalPath, nil
	}

	s.inflightMu.Lock()
	if job, exists := s.inflight[cacheKey]; exists {
		s.inflightMu.Unlock()
		select {
		case <-job.done:
			return job.path, job.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	job := &inflightJob{done: make(chan struct{})}
	s.inflight[cacheKey] = job
	s.inflightMu.Unlock()

	go func() {
		defer func() {
			s.inflightMu.Lock()
			delete(s.inflight, cacheKey)
			s.inflightMu.Unlock()
			close(job.done)
		}()

		// Use an independent generous timeout so a client reconnect doesn't abort
		// decryption halfway for subsequent range requests.
		decCtx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()

		if err := s.decryptSem.Acquire(decCtx); err != nil {
			job.err = err
			return
		}
		defer s.decryptSem.Release()

		if info, err := os.Stat(finalPath); err == nil && info.Size() > 0 {
			job.path = finalPath
			return
		}

		err := s.runFFmpegDecrypt(decCtx, entry, finalPath)
		if err != nil {
			job.err = err
			return
		}
		job.path = finalPath
		go s.evictCacheIfNeeded()
	}()

	select {
	case <-job.done:
		return job.path, job.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (s *Service) runFFmpegDecrypt(ctx context.Context, entry *streamEntry, finalPath string) error {
	urls := []string{entry.url}
	if entry.backupURL != "" && entry.backupURL != entry.url {
		urls = append(urls, entry.backupURL)
	}

	var lastErr error
	for _, src := range urls {
		tmpPath := finalPath + "." + randomToken()[:8] + ".tmp.mp4"
		args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-tls_verify", "0"}
		if entry.protected && entry.keyHex != "" {
			args = append(args, "-decryption_key", entry.keyHex)
		}
		args = append(args, "-i", src)
		if entry.audioURL != "" {
			if entry.protected && entry.keyHex != "" {
				args = append(args, "-decryption_key", entry.keyHex)
			}
			args = append(args, "-i", entry.audioURL, "-map", "0:v:0", "-map", "1:a:0")
		} else {
			args = append(args, "-map", "0")
		}
		args = append(args, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", tmpPath)

		cmd := newFFmpegCommand(ctx, s.ffmpegPath, args...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Run(); err != nil {
			_ = os.Remove(tmpPath)
			msg := strings.TrimSpace(stderr.String())
			if msg == "" {
				msg = err.Error()
			}
			lastErr = errors.New(msg)
			continue
		}
		if err := os.Rename(tmpPath, finalPath); err != nil {
			_ = os.Remove(tmpPath)
			lastErr = err
			continue
		}
		return nil
	}
	return lastErr
}

func (s *Service) cleanupLoop() {
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now()
		s.mu.Lock()
		for k, v := range s.tokens {
			if now.After(v.expiresAt) {
				delete(s.tokens, k)
			}
		}
		for k, v := range s.playbackCache {
			if now.After(v.expiresAt) {
				delete(s.playbackCache, k)
			}
		}
		s.mu.Unlock()
		s.evictCacheIfNeeded()
		if s.vmp4 != nil {
			s.vmp4.EvictDisk()
			s.vmp4.PruneSessions()
		}
		if s.vff != nil {
			s.vff.PruneIdle()
		}
		if s.vffmse != nil {
			s.vffmse.PruneIdle()
		}
	}
}

func (s *Service) evictCacheIfNeeded() {
	entries, err := os.ReadDir(s.cacheDir)
	if err != nil {
		return
	}
	type fileItem struct {
		path    string
		size    int64
		modTime time.Time
	}
	var items []fileItem
	var total int64
	staleCutoff := time.Now().Add(-6 * time.Hour)
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(s.cacheDir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		// Clean up abandoned temp files older than 30 minutes
		if strings.Contains(e.Name(), ".tmp.") {
			if info.ModTime().Before(time.Now().Add(-30 * time.Minute)) {
				_ = os.Remove(p)
			}
			continue
		}
		if info.ModTime().Before(staleCutoff) {
			_ = os.Remove(p)
			continue
		}
		total += info.Size()
		items = append(items, fileItem{path: p, size: info.Size(), modTime: info.ModTime()})
	}
	if total <= s.maxCacheBytes {
		return
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].modTime.Before(items[j].modTime)
	})
	for _, it := range items {
		if total <= s.maxCacheBytes*8/10 {
			break
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
		}
	}
}

func cacheFileKey(entry *streamEntry) string {
	h := sha256.Sum256([]byte(entry.episodeID + "|" + entry.definition + "|" + entry.codec + "|" + entry.keyHex))
	return hex.EncodeToString(h[:16])
}

func randomToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func streamRank(s model.Stream) int {
	if s.Height > 0 {
		return s.Height
	}
	n := 0
	for _, r := range s.Definition {
		if r < '0' || r > '9' {
			break
		}
		n = n*10 + int(r-'0')
	}
	if n > 0 {
		return n
	}
	return s.Width
}

// isUnsupportedCodec reports whether a stream carries a private App-side codec
// (bytevc2 / bvc2) that neither FFmpeg nor the browser exposes a decoder for.
// Such streams cannot be remuxed by the backend proxy nor played via MSE, so the
// caller must fall back to another quality. device_level=1 normally avoids this,
// but the server still occasionally serves bytevc2 for lower resolutions.
func isUnsupportedCodec(codec string) bool {
	c := strings.ToLower(strings.TrimSpace(codec))
	return strings.Contains(c, "bvc2") || strings.Contains(c, "bytevc2")
}

func codecPreference(codec string) int {
	if isUnsupportedCodec(codec) {
		return 0
	}
	c := strings.ToLower(codec)
	switch {
	case strings.Contains(c, "264"), strings.Contains(c, "avc"):
		return 3
	case strings.Contains(c, "265"), strings.Contains(c, "hevc"), strings.Contains(c, "hvc"):
		return 2
	default:
		return 1
	}
}

func sanitizeFilename(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	replacer := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "*", "_", "?", "_", "\"", "", "<", "_", ">", "_", "|", "_")
	return replacer.Replace(name)
}

package media

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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
}

// PlaybackInfo is returned to the frontend for one episode.
type PlaybackInfo struct {
	EpisodeID       string         `json:"episode_id"`
	VideoID         string         `json:"video_id,omitempty"`
	DurationSeconds int            `json:"duration_seconds,omitempty"`
	ExpiresAt       int64          `json:"expires_at,omitempty"`
	Protected       bool           `json:"protected"`
	FFmpegAvailable bool           `json:"ffmpeg_available"`
	DefaultToken    string         `json:"default_token,omitempty"`
	Streams         []StreamOption `json:"streams"`
}

type streamEntry struct {
	token      string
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

	decryptSem chan struct{}
	imgSem     chan struct{}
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
		decryptSem:    make(chan struct{}, cfg.MaxConcurrent),
		imgSem:        make(chan struct{}, 8),
	}

	go s.cleanupLoop()
	return s, nil
}

// FFmpegAvailable reports whether ffmpeg was found for decrypting protected episodes.
func (s *Service) FFmpegAvailable() bool {
	return s.ffmpegPath != ""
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
func (s *Service) Resolve(ctx context.Context, client *sdk.Client, episodeID string, forceRefresh bool) (*PlaybackInfo, error) {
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

	options := make([]StreamOption, 0, len(usable))
	entries := make([]*streamEntry, 0, len(usable))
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

		cmd := exec.CommandContext(ctx, s.ffmpegPath, args...)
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

		select {
		case s.decryptSem <- struct{}{}:
			defer func() { <-s.decryptSem }()
		case <-decCtx.Done():
			job.err = decCtx.Err()
			return
		}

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

		cmd := exec.CommandContext(ctx, s.ffmpegPath, args...)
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

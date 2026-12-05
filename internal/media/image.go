package media

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ServeImage proxies an allowed upstream image and transparently transcodes
// HEIC/HEIF images (which Chrome/Edge/Firefox cannot display natively) into JPEG
// using ffmpeg, caching results on disk keyed by stable host+path.
func (s *Service) ServeImage(w http.ResponseWriter, r *http.Request, raw string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		http.Error(w, "missing url", http.StatusBadRequest)
		return
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		http.Error(w, "invalid url", http.StatusBadRequest)
		return
	}
	if !isAllowedImageHost(u.Hostname()) {
		http.Error(w, "host not allowed", http.StatusForbidden)
		return
	}

	imgDir := filepath.Join(s.cacheDir, "images")
	_ = os.MkdirAll(imgDir, 0o755)

	// Key by host + path so signed query rotations still hit cache for identical posters.
	h := sha256.Sum256([]byte(strings.ToLower(u.Host) + u.Path))
	key := hex.EncodeToString(h[:16])

	// Check cached jpeg or raw file
	for _, ext := range []struct {
		suffix string
		ct     string
	}{
		{".jpg", "image/jpeg"},
		{".webp", "image/webp"},
		{".png", "image/png"},
	} {
		p := filepath.Join(imgDir, key+ext.suffix)
		if info, err := os.Stat(p); err == nil && info.Size() > 0 {
			now := time.Now()
			_ = os.Chtimes(p, now, now)
			w.Header().Set("Content-Type", ext.ct)
			w.Header().Set("Cache-Control", "public, max-age=86400")
			http.ServeFile(w, r, p)
			return
		}
	}

	jobKey := "img:" + key
	s.inflightMu.Lock()
	if job, exists := s.inflight[jobKey]; exists {
		s.inflightMu.Unlock()
		select {
		case <-job.done:
			if job.err != nil {
				http.Error(w, "image fetch failed", http.StatusBadGateway)
				return
			}
			serveCachedImageFile(w, r, job.path)
			return
		case <-r.Context().Done():
			return
		}
	}
	job := &inflightJob{done: make(chan struct{})}
	s.inflight[jobKey] = job
	s.inflightMu.Unlock()

	go func() {
		defer func() {
			s.inflightMu.Lock()
			delete(s.inflight, jobKey)
			s.inflightMu.Unlock()
			close(job.done)
		}()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		p, err := s.fetchAndCacheImage(ctx, raw, u, imgDir, key)
		if err != nil {
			job.err = err
			return
		}
		job.path = p
		go evictImageCache(imgDir, 128<<20)
	}()

	select {
	case <-job.done:
		if job.err != nil {
			s.logger.Printf("image proxy error (%s): %v", u.Host, job.err)
			http.Error(w, "image unavailable", http.StatusBadGateway)
			return
		}
		serveCachedImageFile(w, r, job.path)
	case <-r.Context().Done():
	}
}

func (s *Service) fetchAndCacheImage(ctx context.Context, raw string, u *url.URL, imgDir, key string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Linux; Android 14)")
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 10<<20))
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", fmt.Errorf("empty image body")
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if isHEIC(ct, u.Path, data) {
		if !s.FFmpegAvailable() {
			return "", fmt.Errorf("ffmpeg unavailable for HEIC image")
		}
		return s.transcodeHEICToJPEG(ctx, data, imgDir, key)
	}

	ext := ".jpg"
	switch {
	case strings.Contains(ct, "webp") || (len(data) >= 12 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP"):
		ext = ".webp"
	case strings.Contains(ct, "png") || (len(data) >= 8 && bytes.Equal(data[:4], []byte{0x89, 'P', 'N', 'G'})):
		ext = ".png"
	}

	finalPath := filepath.Join(imgDir, key+ext)
	tmpPath := finalPath + "." + randomToken()[:6] + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		return "", err
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	return finalPath, nil
}

func (s *Service) transcodeHEICToJPEG(ctx context.Context, data []byte, imgDir, key string) (string, error) {
	select {
	case s.imgSem <- struct{}{}:
		defer func() { <-s.imgSem }()
	case <-ctx.Done():
		return "", ctx.Err()
	}

	inPath := filepath.Join(imgDir, key+"."+randomToken()[:6]+".in.heic")
	outTmp := filepath.Join(imgDir, key+"."+randomToken()[:6]+".out.jpg")
	finalPath := filepath.Join(imgDir, key+".jpg")

	if err := os.WriteFile(inPath, data, 0o644); err != nil {
		return "", err
	}
	defer os.Remove(inPath)

	cmd := exec.CommandContext(ctx, s.ffmpegPath,
		"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-threads", "1",
		"-i", inPath,
		"-frames:v", "1",
		"-q:v", "5",
		outTmp,
	)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(outTmp)
		return "", fmt.Errorf("ffmpeg heic decode: %s (%w)", strings.TrimSpace(stderr.String()), err)
	}
	if err := os.Rename(outTmp, finalPath); err != nil {
		_ = os.Remove(outTmp)
		return "", err
	}
	return finalPath, nil
}

// PrefetchImages warms the local JPEG cache for a batch of poster URLs in the background.
func (s *Service) PrefetchImages(urls []string) {
	if len(urls) == 0 {
		return
	}
	if len(urls) > 12 {
		urls = urls[:12]
	}
	imgDir := filepath.Join(s.cacheDir, "images")
	_ = os.MkdirAll(imgDir, 0o755)
	for _, raw := range urls {
		raw := strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isAllowedImageHost(u.Hostname()) {
			continue
		}
		h := sha256.Sum256([]byte(strings.ToLower(u.Host) + u.Path))
		key := hex.EncodeToString(h[:16])
		if _, err := os.Stat(filepath.Join(imgDir, key+".jpg")); err == nil {
			continue
		}
		go func(rawURL string, parsed *url.URL, k string) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, _ = s.fetchAndCacheImage(ctx, rawURL, parsed, imgDir, k)
		}(raw, u, key)
	}
}

func serveCachedImageFile(w http.ResponseWriter, r *http.Request, p string) {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".webp":
		w.Header().Set("Content-Type", "image/webp")
	case ".png":
		w.Header().Set("Content-Type", "image/png")
	default:
		w.Header().Set("Content-Type", "image/jpeg")
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeFile(w, r, p)
}

func isHEIC(contentType, urlPath string, data []byte) bool {
	if strings.Contains(contentType, "heic") || strings.Contains(contentType, "heif") {
		return true
	}
	lp := strings.ToLower(urlPath)
	if strings.HasSuffix(lp, ".heic") || strings.HasSuffix(lp, ".heif") {
		return true
	}
	// ISO BMFF ftyp box check (bytes 4..12)
	if len(data) >= 12 && string(data[4:8]) == "ftyp" {
		brand := strings.ToLower(string(data[8:12]))
		switch brand {
		case "heic", "heix", "hevc", "hevx", "mif1", "msf1", "heif":
			return true
		}
	}
	return false
}

func isAllowedImageHost(hostname string) bool {
	host := strings.ToLower(hostname)
	for _, suffix := range []string{
		".byteimg.com",
		".ibytedtos.com",
		".pstatp.com",
		".fqnovelpic.com",
		".fqnovel.com",
		".snssdk.com",
		".douyinpic.com",
		".toutiaoimg.com",
		".zjcdn.com",
	} {
		if strings.HasSuffix(host, suffix) {
			return true
		}
	}
	return false
}

func evictImageCache(dir string, maxBytes int64) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type item struct {
		path    string
		size    int64
		modTime time.Time
	}
	var items []item
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		p := filepath.Join(dir, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		if strings.Contains(e.Name(), ".tmp") || strings.Contains(e.Name(), ".in.") || strings.Contains(e.Name(), ".out.") {
			if info.ModTime().Before(time.Now().Add(-5 * time.Minute)) {
				_ = os.Remove(p)
			}
			continue
		}
		total += info.Size()
		items = append(items, item{path: p, size: info.Size(), modTime: info.ModTime()})
	}
	if total <= maxBytes {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].modTime.Before(items[j].modTime) })
	for _, it := range items {
		if total <= maxBytes*8/10 {
			break
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
		}
	}
}

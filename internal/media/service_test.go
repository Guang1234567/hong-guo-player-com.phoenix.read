package media

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestServeClearStreamWithRange(t *testing.T) {
	payload := []byte("0123456789abcdefghijklmnopqrstuvwxyz")
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Accept-Ranges", "bytes")
		if r.Header.Get("Range") == "bytes=0-9" {
			w.Header().Set("Content-Range", "bytes 0-9/36")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:10])
			return
		}
		_, _ = w.Write(payload)
	}))
	defer upstream.Close()

	svc, err := NewService(Config{CacheDir: t.TempDir(), MaxCacheMB: 10})
	if err != nil {
		t.Fatal(err)
	}
	svc.tokens["tok1"] = &streamEntry{
		token:      "tok1",
		episodeID:  "10001",
		definition: "720p",
		url:        upstream.URL,
		expiresAt:  time.Now().Add(time.Hour),
	}

	req := httptest.NewRequest(http.MethodGet, "/api/stream/tok1", nil)
	req.Header.Set("Range", "bytes=0-9")
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, req, "tok1")

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206, got %d", rec.Code)
	}
	if rec.Body.String() != "0123456789" {
		t.Fatalf("unexpected body: %q", rec.Body.String())
	}
}

func TestExpiredTokenReturnsNotFound(t *testing.T) {
	svc, err := NewService(Config{CacheDir: t.TempDir(), MaxCacheMB: 10})
	if err != nil {
		t.Fatal(err)
	}
	svc.tokens["expired"] = &streamEntry{
		token:     "expired",
		expiresAt: time.Now().Add(-time.Minute),
	}
	req := httptest.NewRequest(http.MethodGet, "/api/stream/expired", nil)
	rec := httptest.NewRecorder()
	svc.ServeStream(rec, req, "expired")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec.Code)
	}
}

func TestCacheEviction(t *testing.T) {
	dir := t.TempDir()
	svc, err := NewService(Config{CacheDir: dir, MaxCacheMB: 1})
	if err != nil {
		t.Fatal(err)
	}
	svc.maxCacheBytes = 100
	oldFile := filepath.Join(dir, "old.mp4")
	newFile := filepath.Join(dir, "new.mp4")
	_ = os.WriteFile(oldFile, make([]byte, 70), 0o644)
	_ = os.WriteFile(newFile, make([]byte, 70), 0o644)
	past := time.Now().Add(-time.Hour)
	_ = os.Chtimes(oldFile, past, past)

	svc.evictCacheIfNeeded()

	if _, err := os.Stat(oldFile); !os.IsNotExist(err) {
		t.Fatalf("expected oldest file to be evicted")
	}
	if _, err := os.Stat(newFile); err != nil {
		t.Fatalf("expected newest file to remain: %v", err)
	}
}

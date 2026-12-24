package vffgo

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// 并发两次批量取数、命中同一簇未命中样本：singleflight 应把同区间回源合并为一次，
// 第二个请求要么等待首取者的密文段复用，要么在首取者回填后命中缓存，都不得再发 Range。
func TestZZVffgoClusterSingleflight(t *testing.T) {
	const total = 250
	up := make([]byte, total)
	for i := range up {
		up[i] = byte(i % 251)
	}

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var lo, hi int
		rg := strings.TrimPrefix(r.Header.Get("Range"), "bytes=")
		if _, err := fmt.Sscanf(rg, "%d-%d", &lo, &hi); err != nil {
			t.Errorf("parse Range %q: %v", rg, err)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", lo, hi, total))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(up[lo : hi+1])
	}))
	defer srv.Close()

	mgr := NewManager(&fakeBackend{
		fetch: func(ctx context.Context, src Source, start, end int64) ([]byte, int64, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
			if err != nil {
				return nil, 0, err
			}
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				return nil, 0, err
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			return body, start, err
		},
	}, t.TempDir(), 1<<20)

	src := Source{SeriesID: "s", EpisodeID: "e", URL: srv.URL}
	samples := []VirtualSample{
		{Track: "video", SampleIdx: 0, SrcOffset: 100, Size: 50},
		{Track: "video", SampleIdx: 1, SrcOffset: 150, Size: 50},
		{Track: "video", SampleIdx: 2, SrcOffset: 200, Size: 50},
	}

	ctx := context.Background()
	start := make(chan struct{})
	var wg sync.WaitGroup
	var res1, res2 [][]byte
	var err1, err2 error
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(which int) {
			defer wg.Done()
			<-start
			plain, err := mgr.samplesPlain(ctx, src, samples)
			if which == 0 {
				res1, err1 = plain, err
			} else {
				res2, err2 = plain, err
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if err1 != nil || err2 != nil {
		t.Fatalf("err1=%v err2=%v", err1, err2)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("upstream Range requests=%d, want 1 (cluster singleflight dedup)", got)
	}

	for i, vs := range samples {
		want := up[vs.SrcOffset : vs.SrcOffset+uint64(vs.Size)]
		if !bytes.Equal(res1[i], want) {
			t.Errorf("res1 sample %d mismatch: len=%d", i, len(res1[i]))
		}
		if !bytes.Equal(res2[i], want) {
			t.Errorf("res2 sample %d mismatch: len=%d", i, len(res2[i]))
		}
	}
}

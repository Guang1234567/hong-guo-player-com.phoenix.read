package vffgo

import (
	"bytes"
	"testing"
)

func testSrc(series, episode, def, codec, key string) Source {
	return Source{
		SeriesID:   series,
		EpisodeID:  episode,
		Definition: def,
		Codec:      codec,
		KeyHex:     key,
	}
}

func testSample(track string, idx int) VirtualSample {
	return VirtualSample{Track: track, SampleIdx: idx}
}

func TestZZVffgoCacheMemHit(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	src := testSrc("s1", "e1", "720p", "h264", "key-1")
	prefix := flowPrefix(src)
	vs := testSample("video", 0)
	payload := []byte("sample-payload-001")
	c.Put(prefix, vs, payload)

	plain, hits := c.Collect(prefix, []VirtualSample{vs})
	if hits[0] != srcMem {
		t.Fatal("memory miss after Put")
	}
	if !bytes.Equal(plain[0], payload) {
		t.Fatalf("first=%q", plain[0])
	}

	plain, hits = c.Collect(prefix, []VirtualSample{vs})
	if hits[0] != srcMem {
		t.Fatal("second memory miss")
	}
	if !bytes.Equal(plain[0], payload) {
		t.Errorf("second=%q", plain[0])
	}
}

// PutBatch 跨多段一次性回填后，各段样本都应命中。
func TestZZVffgoCachePutBatch(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	src := testSrc("s", "e", "720p", "h264", "key-1")
	prefix := flowPrefix(src)

	idxs := []int{0, 1, 256, 257, 512}
	items := make([]VirtualSample, len(idxs))
	plains := make([][]byte, len(idxs))
	for i, idx := range idxs {
		items[i] = testSample("video", idx)
		plains[i] = []byte("batch-" + string(rune(idx)))
	}
	c.PutBatch(prefix, items, plains)

	plain, hits := c.Collect(prefix, items)
	for i := range idxs {
		if hits[i] != srcMem {
			t.Errorf("idx %d miss after PutBatch", idxs[i])
			continue
		}
		if !bytes.Equal(plain[i], plains[i]) {
			t.Errorf("idx %d payload=%q want %q", idxs[i], plain[i], plains[i])
		}
	}
}

// PutBatch 混音视频轨时，两轨样本必须各自落桶、不能串。
func TestZZVffgoCachePutBatchMixedTrack(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	src := testSrc("s", "e", "720p", "h264", "key-1")
	prefix := flowPrefix(src)

	items := []VirtualSample{testSample("video", 0), testSample("audio", 0)}
	plains := [][]byte{[]byte("v-plain"), []byte("a-plain")}
	c.PutBatch(prefix, items, plains)

	plain, hits := c.Collect(prefix, items)
	if hits[0] != srcMem || !bytes.Equal(plain[0], []byte("v-plain")) {
		t.Errorf("video track leaked: %v %q", hits[0], plain[0])
	}
	if hits[1] != srcMem || !bytes.Equal(plain[1], []byte("a-plain")) {
		t.Errorf("audio track leaked: %v %q", hits[1], plain[1])
	}
}

// 不同清晰度 / 密钥的同集流必须分桶，不能串缓存。
func TestZZVffgoCacheFlowIsolation(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)

	srcA := testSrc("s", "e", "720p", "h264", "key-A")
	srcB := testSrc("s", "e", "1080p", "h264", "key-B")
	prefixA, prefixB := flowPrefix(srcA), flowPrefix(srcB)
	vs := testSample("video", 0)
	c.Put(prefixA, vs, []byte("A-plain"))

	plainB, hitsB := c.Collect(prefixB, []VirtualSample{vs})
	if hitsB[0] == srcMem {
		t.Error("different definition/key must not hit A's samples")
	}
	if plainB[0] != nil {
		t.Errorf("leaked plain from another flow: %q", plainB[0])
	}

	// 同身份再次取 A 仍命中。
	if plainA, hitsA := c.Collect(prefixA, []VirtualSample{vs}); hitsA[0] != srcMem || !bytes.Equal(plainA[0], []byte("A-plain")) {
		t.Error("A flow should still hit")
	}
}

// LRU 按整段淘汰：超内存上限后最久未用的段先被回收。
func TestZZVffgoCacheSegmentLRU(t *testing.T) {
	// 内存上限 100B，水位 80B；每样本 30B。
	c := newVffgoCache(t.TempDir(), 100)
	src := testSrc("s", "e", "720p", "h264", "key-1")
	prefix := flowPrefix(src)

	// idx 0 / 256 / 512 分属三个不同段。
	for _, idx := range []int{0, 256, 512} {
		c.Put(prefix, testSample("video", idx), bytes.Repeat([]byte("a"), 30))
	}
	// 再补一段，触发淘汰。
	c.Put(prefix, testSample("video", 768), bytes.Repeat([]byte("d"), 30))

	_, hits := c.Collect(prefix, []VirtualSample{
		testSample("video", 0),
		testSample("video", 768),
	})
	if hits[0] == srcMem {
		t.Error("oldest segment 0 should have been evicted")
	}
	if hits[1] != srcMem {
		t.Error("newest segment 768 should still be cached")
	}
}

func TestZZVffgoSafeID(t *testing.T) {
	cases := map[string]string{
		"7660507391078714430": "7660507391078714430",
		"../etc":              "___etc",
		"a/b\\c":              "a_b_c",
		"":                    "unknown",
	}
	for in, want := range cases {
		if got := vffgoSafeID(in); got != want {
			t.Errorf("vffgoSafeID(%q)=%q want %q", in, got, want)
		}
	}
}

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

func testSample(track string, idx int, offset, size uint64) VirtualSample {
	return VirtualSample{Track: track, SampleIdx: idx, SrcOffset: offset, Size: uint32(size)}
}

// 单段回填后样本应命中缓存，返回密文与回填字节一致；二次访问仍命中。
func TestZZVffgoCacheChunkHit(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	src := testSrc("s1", "e1", "720p", "h264", "key-1")
	prefix := flowPrefix(src)
	payload := []byte("sample-payload-001")
	vs := testSample("video", 0, 0, uint64(len(payload)))
	c.PutCipher(prefix, 0, payload)

	cipher, hits := c.CollectCipher(prefix, []VirtualSample{vs})
	if hits[0] != srcMem {
		t.Fatal("memory miss after PutCipher")
	}
	if !bytes.Equal(cipher[0], payload) {
		t.Fatalf("first=%q", cipher[0])
	}

	cipher, hits = c.CollectCipher(prefix, []VirtualSample{vs})
	if hits[0] != srcMem {
		t.Fatal("second memory miss")
	}
	if !bytes.Equal(cipher[0], payload) {
		t.Errorf("second=%q", cipher[0])
	}
}

// 一整段密文回填覆盖多个样本后，各样本都应从 chunk 命中并切出正确片段。
func TestZZVffgoCachePutCipherBatch(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	src := testSrc("s", "e", "720p", "h264", "key-1")
	prefix := flowPrefix(src)

	raw := make([]byte, 140)
	for i := range raw {
		raw[i] = byte(i)
	}
	// 样本落在 [100,140)、[150,190)、[180,220)，整段从 100 起回填 140B。
	c.PutCipher(prefix, 100, raw)

	items := []VirtualSample{
		testSample("video", 0, 100, 40),
		testSample("video", 1, 150, 40),
		testSample("video", 2, 180, 40),
	}
	cipher, hits := c.CollectCipher(prefix, items)
	for i, vs := range items {
		if hits[i] != srcMem {
			t.Errorf("sample %d miss after PutCipher", i)
			continue
		}
		want := raw[vs.SrcOffset-100 : vs.SrcOffset-100+uint64(vs.Size)]
		if !bytes.Equal(cipher[i], want) {
			t.Errorf("sample %d payload=%q want %q", i, cipher[i], want)
		}
	}
}

// 不分轨：同流 video/audio 样本按上游偏移落同一 chunk 桶，互不覆盖。
func TestZZVffgoCacheMixedTrack(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	src := testSrc("s", "e", "720p", "h264", "key-1")
	prefix := flowPrefix(src)

	raw := bytes.Repeat([]byte("y"), 100)
	c.PutCipher(prefix, 100, raw)

	items := []VirtualSample{
		testSample("video", 0, 100, 40),
		testSample("audio", 0, 150, 40),
	}
	cipher, hits := c.CollectCipher(prefix, items)
	if hits[0] != srcMem || !bytes.Equal(cipher[0], raw[:40]) {
		t.Errorf("video leaked: %v %q", hits[0], cipher[0])
	}
	if hits[1] != srcMem || !bytes.Equal(cipher[1], raw[50:90]) {
		t.Errorf("audio leaked: %v %q", hits[1], cipher[1])
	}
}

// 不同清晰度 / 密钥的同集流必须分桶，不能串缓存。
func TestZZVffgoCacheFlowIsolation(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)

	srcA := testSrc("s", "e", "720p", "h264", "key-A")
	srcB := testSrc("s", "e", "1080p", "h264", "key-B")
	prefixA, prefixB := flowPrefix(srcA), flowPrefix(srcB)
	vs := testSample("video", 0, 0, 10)
	c.PutCipher(prefixA, 0, []byte("A-cipher-0"))

	cipherB, hitsB := c.CollectCipher(prefixB, []VirtualSample{vs})
	if hitsB[0] == srcMem {
		t.Error("different definition/key must not hit A's chunks")
	}
	if cipherB[0] != nil {
		t.Errorf("leaked cipher from another flow: %q", cipherB[0])
	}

	if cipherA, hitsA := c.CollectCipher(prefixA, []VirtualSample{vs}); hitsA[0] != srcMem || !bytes.Equal(cipherA[0], []byte("A-cipher-0")) {
		t.Error("A flow should still hit")
	}
}

// LRU 按整 chunk 淘汰：超内存上限后最久未用的 chunk 先被回收。
func TestZZVffgoCacheChunkLRU(t *testing.T) {
	// 内存上限 100B，水位 80B；每段 30B。
	c := newVffgoCache(t.TempDir(), 100)
	src := testSrc("s", "e", "720p", "h264", "key-1")
	prefix := flowPrefix(src)

	// 偏移 0 / 40000 / 80000 / 120000 分属四个不同 chunk（chunkSize 32KiB）。
	for _, off := range []uint64{0, 40000, 80000, 120000} {
		c.PutCipher(prefix, int64(off), bytes.Repeat([]byte("a"), 30))
	}

	_, hits := c.CollectCipher(prefix, []VirtualSample{
		testSample("video", 0, 0, 30),
		testSample("video", 3, 120000, 30),
	})
	if hits[0] == srcMem {
		t.Error("oldest chunk 0 should have been evicted")
	}
	if hits[1] != srcMem {
		t.Error("newest chunk 120000 should still be cached")
	}
}

// 样本横跨 chunk 边界时，读取侧应跨 chunk 拼回完整连续密文。
func TestZZVffgoCacheCrossChunk(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	src := testSrc("s", "e", "720p", "h264", "key-1")
	prefix := flowPrefix(src)

	// 样本从 chunk 边界 32768 之前 68 字节开始，跨两个 chunk，共 100B。
	const off = uint64(vffgoChunkSize - 68)
	raw := make([]byte, 100)
	for i := range raw {
		raw[i] = byte(i)
	}
	c.PutCipher(prefix, int64(off), raw)

	vs := testSample("video", 0, off, 100)
	cipher, hits := c.CollectCipher(prefix, []VirtualSample{vs})
	if hits[0] != srcMem {
		t.Fatal("cross-chunk sample miss")
	}
	if !bytes.Equal(cipher[0], raw) {
		t.Fatalf("cross-chunk reassemble len=%d want %d", len(cipher[0]), len(raw))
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

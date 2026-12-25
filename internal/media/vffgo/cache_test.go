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

// 单段回填后 readPrefix 连续命中，字节与回填一致；二次访问仍命中。
func TestZZVffgoCacheChunkHit(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s1", "e1", "720p", "h264", "key-1"))
	payload := []byte("sample-payload-001")
	c.PutCipher(prefix, 0, payload)

	if got := c.readPrefix(prefix, 0, int64(len(payload))); !bytes.Equal(got, payload) {
		t.Fatalf("first=%q", got)
	}
	if got := c.readPrefix(prefix, 0, int64(len(payload))); !bytes.Equal(got, payload) {
		t.Errorf("second=%q", got)
	}
}

// 一整段密文回填覆盖多个偏移区间后，readPrefix 各段都能切出正确片段。
func TestZZVffgoCachePutCipherBatch(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "key-1"))

	raw := make([]byte, 140)
	for i := range raw {
		raw[i] = byte(i)
	}
	c.PutCipher(prefix, 100, raw)

	for _, off := range []uint64{100, 150, 180} {
		got := c.readPrefix(prefix, int64(off), 40)
		want := raw[off-100 : off-100+40]
		if !bytes.Equal(got, want) {
			t.Errorf("off=%d payload=%q want %q", off, got, want)
		}
	}
}

// 不分轨：同流 video/audio 偏移落同一 chunk 桶，互不覆盖。
func TestZZVffgoCacheMixedTrack(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "key-1"))

	raw := bytes.Repeat([]byte("y"), 100)
	c.PutCipher(prefix, 100, raw)

	if got := c.readPrefix(prefix, 100, 40); !bytes.Equal(got, raw[:40]) {
		t.Errorf("video leaked: %q", got)
	}
	if got := c.readPrefix(prefix, 150, 40); !bytes.Equal(got, raw[50:90]) {
		t.Errorf("audio leaked: %q", got)
	}
}

// 不同清晰度 / 密钥的同集流必须分桶，不能串缓存。
func TestZZVffgoCacheFlowIsolation(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)

	srcA := testSrc("s", "e", "720p", "h264", "key-A")
	srcB := testSrc("s", "e", "1080p", "h264", "key-B")
	prefixA, prefixB := flowPrefix(srcA), flowPrefix(srcB)
	c.PutCipher(prefixA, 0, []byte("A-cipher-0"))

	if c.hasAt(prefixB, 0) {
		t.Error("different definition/key must not hit A's chunks")
	}
	if got := c.readPrefix(prefixB, 0, 10); got != nil {
		t.Errorf("leaked cipher from another flow: %q", got)
	}
	if got := c.readPrefix(prefixA, 0, 10); !bytes.Equal(got, []byte("A-cipher-0")) {
		t.Error("A flow should still hit")
	}
}

// #333：五段身份相同但回源 URL 不同（备用线路 / 重签名流）时，内容指纹段应把两条流分到
// 不同缓存桶；同一 URL 重复计算指纹须稳定一致，不能让同一流跨会话落到不同桶。
func TestZZVffgoCacheURLFingerprint(t *testing.T) {
	base := Source{SeriesID: "s", EpisodeID: "e", Definition: "720p", Codec: "h264", KeyHex: "k"}
	sameURL := base
	sameURL.URL = "https://cdn.example.com/v/abc.mp4?sign=1"
	altURL := base
	altURL.URL = "https://cdn.example.com/v/def.mp4?sign=2"
	altBackup := base
	altBackup.BackupURL = "https://backup.example.com/v/abc.mp4"

	if flowPrefix(base) != flowPrefix(base) {
		t.Error("fingerprint must be stable for the same Source")
	}
	if flowPrefix(sameURL) == flowPrefix(altURL) {
		t.Error("different primary URL must map to different flow buckets")
	}
	if flowPrefix(base) == flowPrefix(altBackup) {
		t.Error("different backup URL must map to different flow buckets")
	}

	c := newVffgoCache(t.TempDir(), 1<<20)
	c.PutCipher(flowPrefix(sameURL), 0, []byte("url-A-cipher"))
	if c.hasAt(flowPrefix(altURL), 0) {
		t.Error("alt URL must not hit same-identity flow's chunks")
	}
}

// LRU 按整 chunk 淘汰：超内存上限后最久未用的 chunk 先被回收。
func TestZZVffgoCacheChunkLRU(t *testing.T) {
	// 内存上限 100B，水位 80B；每段 30B。
	c := newVffgoCache(t.TempDir(), 100)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "key-1"))

	// 偏移 0 / 40000 / 80000 / 120000 分属四个不同 chunk（chunkSize 32KiB）。
	for _, off := range []uint64{0, 40000, 80000, 120000} {
		c.PutCipher(prefix, int64(off), bytes.Repeat([]byte("a"), 30))
	}

	if c.hasAt(prefix, 0) {
		t.Error("oldest chunk 0 should have been evicted")
	}
	if !c.hasAt(prefix, 120000) {
		t.Error("newest chunk 120000 should still be cached")
	}
}

// 样本横跨 chunk 边界时，读取侧应跨 chunk 拼回完整连续密文。
func TestZZVffgoCacheCrossChunk(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "key-1"))

	// 从 chunk 边界 32768 之前 68 字节开始，跨两个 chunk，共 100B。
	const off = uint64(vffgoChunkSize - 68)
	raw := make([]byte, 100)
	for i := range raw {
		raw[i] = byte(i)
	}
	c.PutCipher(prefix, int64(off), raw)

	if got := c.readPrefix(prefix, int64(off), 100); !bytes.Equal(got, raw) {
		t.Fatalf("cross-chunk reassemble len=%d want %d", len(got), len(raw))
	}
}

// 同一 chunk 被多段分离的 Range 先后回填（交叠合并 + 右端扩展）后，跨 chunk 命中读取
// 必须拼回与原始密文逐字节一致的内容。模拟多轮 seek 产生的重叠回填。
func TestZZVffgoCacheMultiPutReassemble(t *testing.T) {
	const total = 100000
	orig := make([]byte, total)
	for i := range orig {
		orig[i] = byte(i & 0xff)
	}
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "key-1"))

	// 三段回填：[0,40000)、[30000,70000)（与前一段在 chunk1 交叠并扩到 chunk2）、[70000,100000)。
	c.PutCipher(prefix, 0, orig[0:40000])
	c.PutCipher(prefix, 30000, orig[30000:70000])
	c.PutCipher(prefix, 70000, orig[70000:100000])

	got := c.readPrefix(prefix, 0, total)
	if len(got) != total {
		t.Fatalf("reassembled len=%d want %d", len(got), total)
	}
	if !bytes.Equal(got, orig) {
		t.Fatal("multi-put reassembled bytes mismatch")
	}
}

// 同一 chunk 内不相交回填：后写段替换旧段（蓝本包络口径，不另存内部空洞位）；
// 区间断点由 readPrefix 遇停负责，缓存层不保留被顶掉的旧段。
func TestZZVffgoCacheDisjointReplace(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "key-1"))

	// chunk0 先回填 [0,100)，再回填同 chunk 不相交的 [200,300)。
	c.PutCipher(prefix, 0, bytes.Repeat([]byte("a"), 100))
	c.PutCipher(prefix, 200, bytes.Repeat([]byte("b"), 100))

	if c.hasAt(prefix, 0) {
		t.Error("disjoint old span must be replaced (miss)")
	}
	if got := c.readPrefix(prefix, 200, 100); !bytes.Equal(got, bytes.Repeat([]byte("b"), 100)) {
		t.Errorf("new span wrong: %q", got)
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

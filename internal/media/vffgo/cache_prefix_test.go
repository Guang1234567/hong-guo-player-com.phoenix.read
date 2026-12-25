package vffgo

import (
	"bytes"
	"testing"
)

func zzPrefixRaw(total int64) []byte {
	raw := make([]byte, total)
	for i := range raw {
		raw[i] = byte(i & 0xff)
	}
	return raw
}

// 连续回填后 readPrefix 应从起点连续拼出前缀，字节与上游一致。
func TestZZReadPrefixContinuous(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "k"))
	raw := zzPrefixRaw(40000)
	c.PutCipher(prefix, 0, raw)

	got := c.readPrefix(prefix, 0, 1000)
	if !bytes.Equal(got, raw[:1000]) {
		t.Fatalf("readPrefix(0,1000) len=%d", len(got))
	}
	got = c.readPrefix(prefix, 50, 100)
	if !bytes.Equal(got, raw[50:150]) {
		t.Fatalf("readPrefix(50,100) = %q want %q", got, raw[50:150])
	}
}

// 读到 chunk 内已有包络尾即停，不把后续未回填字节当密文补零。
func TestZZReadPrefixStopsAtChunkHole(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "k"))
	// 回填 [0,40000)：chunk0 全 32768 字节 + chunk1 前 7232 字节。
	raw := zzPrefixRaw(40000)
	c.PutCipher(prefix, 0, raw)

	// 从 chunk1 起点读：只能拿到已回填的 7232 字节，遇断点停。
	got := c.readPrefix(prefix, vffgoChunkSize, 10000)
	if len(got) != 40000-vffgoChunkSize {
		t.Fatalf("len=%d want %d", len(got), 40000-vffgoChunkSize)
	}
	if !bytes.Equal(got, raw[vffgoChunkSize:40000]) {
		t.Fatal("prefix bytes mismatch at chunk1 edge")
	}
}

// 洞扫描：后面已缓存 chunk 起点之前截断；无后续缓存则止于 end。
func TestZZNextHoleEndStopsBeforeCachedChunk(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "k"))
	c.PutCipher(prefix, 0, bytes.Repeat([]byte("a"), 100))
	// chunk2 起点 80000 回填。
	c.PutCipher(prefix, 80000, bytes.Repeat([]byte("b"), 100))

	if end := c.nextHoleEnd(prefix, 200, 100000); end != 79999 {
		t.Errorf("nextHoleEnd=%d want 79999", end)
	}
}

func TestZZNextHoleEndNoLaterChunk(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "k"))
	c.PutCipher(prefix, 0, bytes.Repeat([]byte("a"), 100))

	if end := c.nextHoleEnd(prefix, 200, 100000); end != 100000 {
		t.Errorf("nextHoleEnd=%d want 100000", end)
	}
}

func TestZZHasAt(t *testing.T) {
	c := newVffgoCache(t.TempDir(), 1<<20)
	prefix := flowPrefix(testSrc("s", "e", "720p", "h264", "k"))
	c.PutCipher(prefix, 100, bytes.Repeat([]byte("x"), 50))

	if !c.hasAt(prefix, 100) || !c.hasAt(prefix, 149) {
		t.Error("cached offsets should hit")
	}
	if c.hasAt(prefix, 99) || c.hasAt(prefix, 150) {
		t.Error("outside span should miss")
	}
	if c.hasAt(flowPrefix(testSrc("s", "e", "720p", "h264", "other")), 100) {
		t.Error("other flow must not hit")
	}
}

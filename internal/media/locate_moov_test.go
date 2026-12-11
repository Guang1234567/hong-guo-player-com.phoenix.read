package media

import (
	"encoding/binary"
	"testing"
)

// box32 拼一个 32 位普通盒：size=8+bodyLen，body 用零填充。
func box32(typ string, bodyLen int) []byte {
	b := make([]byte, 8+bodyLen)
	binary.BigEndian.PutUint32(b[0:4], uint32(8+bodyLen))
	copy(b[4:8], typ)
	return b
}

// box64 拼一个 64 位大盒头（size==1 + largesize），不写 payload。
func box64(typ string, large uint64) []byte {
	b := make([]byte, 16)
	binary.BigEndian.PutUint32(b[0:4], 1)
	copy(b[4:8], typ)
	binary.BigEndian.PutUint64(b[8:16], large)
	return b
}

// boxZero 拼一个 size==0 的盒头（延伸到缓冲末尾），不写 payload。
func boxZero(typ string) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint32(b[0:4], 0)
	copy(b[4:8], typ)
	return b
}

// 32 位普通盒：跳过 ftyp/free 后定位到 moov。
func TestLocateMoovU32(t *testing.T) {
	buf := append(box32("ftyp", 8), box32("free", 4)...)
	buf = append(buf, box32("moov", 16)...)

	start, size, ok := locateMoov(buf)
	if !ok {
		t.Fatal("moov not found")
	}
	if start != 28 || size != 24 {
		t.Fatalf("start=%d size=%d, want 28 / 24", start, size)
	}
}

// 64 位大盒：largesize 超过 2^32，断言高位不被截断。
func TestLocateMoovU64NoTruncate(t *testing.T) {
	const large uint64 = 0x1_0000_0100
	buf := append(box32("ftyp", 8), box64("moov", large)...)

	start, size, ok := locateMoov(buf)
	if !ok {
		t.Fatal("moov not found")
	}
	if start != 16 {
		t.Fatalf("start=%d, want 16", start)
	}
	if size != large {
		t.Fatalf("size=%#x, want %#x (high bits lost?)", size, large)
	}
}

// size==0：盒延伸到缓冲末尾，size 取剩余长度。
func TestLocateMoovSizeZero(t *testing.T) {
	buf := append(box32("ftyp", 8), boxZero("moov")...)

	start, size, ok := locateMoov(buf)
	if !ok {
		t.Fatal("moov not found")
	}
	if start != 16 {
		t.Fatalf("start=%d, want 16", start)
	}
	if want := uint64(len(buf) - 16); size != want {
		t.Fatalf("size=%d, want %d", size, want)
	}
}

// 没有 moov 时返回 ok=false。
func TestLocateMoovNotFound(t *testing.T) {
	buf := append(box32("ftyp", 8), box32("free", 4)...)
	if _, _, ok := locateMoov(buf); ok {
		t.Fatal("expected not found")
	}
}

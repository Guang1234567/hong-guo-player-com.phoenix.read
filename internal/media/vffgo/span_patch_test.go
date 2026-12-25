package vffgo

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/binary"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

func zzBox(typ string, payloadLen int) []byte {
	b := make([]byte, 8+payloadLen)
	binary.BigEndian.PutUint32(b[0:4], uint32(len(b)))
	copy(b[4:8], typ)
	return b
}

func TestZZParseBoxesTopLevel(t *testing.T) {
	buf := append(zzBox("ftyp", 12), zzBox("moov", 24)...)
	buf = append(buf, zzBox("mdat", 8)...)

	boxes, err := parseBoxes(buf, 0)
	if err != nil {
		t.Fatalf("parseBoxes: %v", err)
	}
	if len(boxes) != 3 {
		t.Fatalf("boxes=%d, want 3", len(boxes))
	}
	want := []struct {
		typ    string
		offset uint64
		size   uint64
	}{
		{"ftyp", 0, 20},
		{"moov", 20, 32},
		{"mdat", 52, 16},
	}
	for i, w := range want {
		b := boxes[i]
		if string(b.typ[:]) != w.typ || b.offset != w.offset || b.size != w.size {
			t.Errorf("box %d = %s@%d/%d, want %s@%d/%d", i, b.typ, b.offset, b.size, w.typ, w.offset, w.size)
		}
	}
}

func TestZZMakeFreeAndApplyPatches(t *testing.T) {
	// 构造一个 senc 盒，offset=100，size=24（8 头 + 16 载荷）。
	body := make([]byte, 24)
	binary.BigEndian.PutUint32(body[0:4], 24)
	copy(body[4:8], "senc")
	for i := 8; i < 24; i++ {
		body[i] = 0xAB
	}
	box := mp4Box{typ: fourCC("senc"), offset: 100, size: 24, headerSize: 8}

	patches := makeFreePatches(box)
	if len(patches) == 0 {
		t.Fatal("no patches")
	}

	// 模拟一段缓冲 [100,124)，应用补丁后类型应变 free、载荷清零。
	buf := make([]byte, 24)
	copy(buf, body)
	applyBytePatches(buf, 100, patches)
	if string(buf[4:8]) != "free" {
		t.Errorf("type=%q, want free", buf[4:8])
	}
	for i := 8; i < 24; i++ {
		if buf[i] != 0 {
			t.Errorf("payload[%d]=%x, want 0", i, buf[i])
		}
	}

	// 部分相交：缓冲只覆盖 [108,120)，补丁偏移 100 起，相交段应被截断应用，不越界。
	partial := make([]byte, 12)
	for i := range partial {
		partial[i] = 0xAB
	}
	applyBytePatches(partial, 108, patches)
	// 偏移 100-107 不在缓冲内；缓冲内 108-119 属载荷区，应清零。
	for i := range partial {
		if partial[i] != 0 {
			t.Errorf("partial[%d]=%x, want 0", i, partial[i])
		}
	}
}

func TestZZAppendSpansWholeSample(t *testing.T) {
	sample := mp4box.Mp4Sample{Offset: 1000, Size: 300, IV: []byte{1, 2, 3}}
	spans := appendSpansFromSample(nil, sample)
	if len(spans) != 1 {
		t.Fatalf("spans=%d, want 1", len(spans))
	}
	s := spans[0]
	if s.fileStart != 1000 || s.fileEnd != 1300 || s.encOffsetInSample != 0 {
		t.Errorf("span=%+v", s)
	}
}

func TestZZAppendSpansSubsamples(t *testing.T) {
	sample := mp4box.Mp4Sample{
		Offset: 100, Size: 300, IV: []byte{9},
		Subsamples: []mp4box.SubsampleRange{
			{Clear: 20, Encrypted: 80},
			{Clear: 10, Encrypted: 190},
		},
	}
	spans := appendSpansFromSample(nil, sample)
	if len(spans) != 2 {
		t.Fatalf("spans=%d, want 2", len(spans))
	}
	w := []struct{ start, end, encOff uint64 }{
		{120, 200, 0},
		{210, 400, 80},
	}
	for i, want := range w {
		s := spans[i]
		if s.fileStart != want.start || s.fileEnd != want.end || s.encOffsetInSample != want.encOff {
			t.Errorf("span %d = %+v, want start=%d end=%d encOff=%d", i, s, want.start, want.end, want.encOff)
		}
	}
}

func TestZZAppendSpansUnprotected(t *testing.T) {
	sample := mp4box.Mp4Sample{Offset: 100, Size: 300}
	if spans := appendSpansFromSample(nil, sample); len(spans) != 0 {
		t.Errorf("unprotected produced %d spans", len(spans))
	}
}

func TestZZDecryptSpansRoundTrip(t *testing.T) {
	key := []byte("0123456789abcdef")
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	var iv [16]byte
	for i := range iv {
		iv[i] = byte(i + 1)
	}

	plain := make([]byte, 40)
	for i := range plain {
		plain[i] = byte(0xA0 + i)
	}
	// 加密侧：整段 CTR 流。
	ciphertext := make([]byte, 40)
	cipher.NewCTR(block, iv[:]).XORKeyStream(ciphertext, plain)

	span := cencSpan{fileStart: 0, fileEnd: 40, iv: iv, encOffsetInSample: 0}

	// 全量解密。
	full := make([]byte, 40)
	copy(full, ciphertext)
	decryptCENCSpans(block, full, 0, []cencSpan{span})
	for i := range plain {
		if full[i] != plain[i] {
			t.Fatalf("full[%d]=%x, want %x", i, full[i], plain[i])
		}
	}

	// 部分缓冲：只含 [10,30)，span 整段覆盖，相交后 encPos 从 10 起。
	partial := make([]byte, 20)
	copy(partial, ciphertext[10:30])
	decryptCENCSpans(block, partial, 10, []cencSpan{span})
	for i := 0; i < 20; i++ {
		if partial[i] != plain[10+i] {
			t.Fatalf("partial[%d]=%x, want %x", i, partial[i], plain[10+i])
		}
	}
}

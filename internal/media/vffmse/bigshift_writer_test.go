//go:build windows

package vffmse

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// findBox 返回文件中第一个匹配 type 的 (boxOff, payloadOff, payloadEnd)。
func findBox(data []byte, off, end int, typ string) (boxOff, payloadOff, payloadEnd int, ok bool) {
	for off+8 <= end {
		size := binary.BigEndian.Uint32(data[off : off+4])
		t := string(data[off+4 : off+8])
		hdr := 8
		if size == 1 {
			size = uint32(binary.BigEndian.Uint64(data[off+8 : off+16]))
			hdr = 16
		}
		if size == 0 {
			size = uint32(end - off)
		}
		pe := off + int(size)
		if pe > end {
			pe = end
		}
		if t == typ {
			return off, off + hdr, pe, true
		}
		switch t {
		case "moov", "trak", "mdia", "minf", "stbl", "edts", "dinf", "mvex":
			if b, po, pn, hit := findBox(data, off+hdr, pe, typ); hit {
				return b, po, pn, true
			}
		}
		off += int(size)
	}
	return 0, 0, 0, false
}

// TestMakeBigShiftSample 复制 negcts 对照片，把 ctts 第一条 offset 改成大负值
// （−16384 刻度，超过一个 GOP 间距 15360），让库解析出 dts_shift ≥ GOP 间距。
// box 长度不变，仅同长度改写 offset 字段，不破坏容器结构。
func TestMakeBigShiftSample(t *testing.T) {
	src := filepath.Join("..", "..", "..", "bin", "probe_negcts.mp4")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Skipf("source missing: %v", err)
	}
	_, po, pn, ok := findBox(data, 0, len(data), "ctts")
	if !ok {
		t.Fatal("ctts box not found")
	}
	if pn-po < 12 {
		t.Fatal("ctts payload too short")
	}
	count := binary.BigEndian.Uint32(data[po+4 : po+8])
	if count == 0 {
		t.Fatal("ctts empty")
	}
	// 第一条 entry: count(4) + offset(4)，offset 在 po+8+4。
	offField := po + 12
	shift := int32(-16384)
	binary.BigEndian.PutUint32(data[offField:offField+4], uint32(shift))

	out := filepath.Join("..", "..", "..", "bin", "probe_bigshift.mp4")
	if err := os.WriteFile(out, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s, ctts entries=%d, first offset=-16384", out, count)
}

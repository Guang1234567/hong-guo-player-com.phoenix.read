//go:build windows

package vffmse

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func walkList(data []byte, off, end, depth int) {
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
		fmt.Printf("%*s%s size=%d\n", depth*2, "", t, size)
		switch t {
		case "moov", "trak", "mdia", "minf", "stbl", "edts", "dinf", "mvex":
			walkList(data, off+hdr, pe, depth+1)
		}
		off += int(size)
	}
}

func TestListBoxes(t *testing.T) {
	src := filepath.Join("..", "..", "..", "bin", "probe_negcts.mp4")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Skip(err)
	}
	walkList(data, 0, len(data), 0)
	if _, po, pn, ok := findBox(data, 0, len(data), "elst"); ok {
		ver := data[po]
		count := binary.BigEndian.Uint32(data[po+4 : po+8])
		t.Logf("elst version=%d count=%d payload=%d", ver, count, pn-po)
		entry := 12
		p := po + 8
		for i := uint32(0); i < count; i++ {
			dur := binary.BigEndian.Uint32(data[p : p+4])
			mt := int32(binary.BigEndian.Uint32(data[p+4 : p+8]))
			t.Logf("  entry %d duration=%d media_time=%d", i, dur, mt)
			p += entry
		}
	}
}

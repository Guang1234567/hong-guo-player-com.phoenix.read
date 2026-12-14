//go:build windows

package vffmse

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// walkBoxes 递归遍历 MP4 box 树，对每个 box 回调其 payload（去掉 8/16 字节头）。
func walkBoxes(data []byte, off, end int, cb func(typ string, payload []byte)) {
	for off+8 <= end {
		size := binary.BigEndian.Uint32(data[off : off+4])
		typ := string(data[off+4 : off+8])
		hdr := 8
		if size == 1 {
			size = uint32(binary.BigEndian.Uint64(data[off+8 : off+16]))
			hdr = 16
		}
		if size == 0 {
			size = uint32(end - off)
		}
		payloadEnd := off + int(size)
		if payloadEnd > end {
			payloadEnd = end
		}
		cb(typ, data[off+hdr:payloadEnd])
		switch typ {
		case "moov", "trak", "mdia", "minf", "stbl", "edts", "dinf", "mvex":
			walkBoxes(data, off+hdr, payloadEnd, cb)
		}
		off += int(size)
	}
}

// parseCtts 解 ctts box：version/flags(4) + entry_count(4)，每条 sample_count(32)
// + sample_offset(32 有符号)。返回展开到每样本的 offset 序列。
func parseCtts(payload []byte) []int32 {
	if len(payload) < 8 {
		return nil
	}
	count := binary.BigEndian.Uint32(payload[4:8])
	var offsets []int32
	p := 8
	for i := uint32(0); i < count && p+8 <= len(payload); i++ {
		n := binary.BigEndian.Uint32(payload[p : p+4])
		off := int32(binary.BigEndian.Uint32(payload[p+4 : p+8]))
		for k := uint32(0); k < n; k++ {
			offsets = append(offsets, off)
		}
		p += 8
	}
	return offsets
}

// TestCttsRawOffsets 直读容器 ctts 表，核对负 composition offset 是否真实写在文件里
// （dts_shift>0 的容器根源），而不是库计算出来的。对比 negcts（负 offset）与
// bframes（非负 offset）两个对照片。
func TestCttsRawOffsets(t *testing.T) {
	bin := filepath.Join("..", "..", "..", "bin")
	pairs := []struct{ name, file string }{
		{"negcts", "probe_negcts.mp4"},
		{"bframes", "probe_bframes.mp4"},
	}
	for _, pr := range pairs {
		path := filepath.Join(bin, pr.file)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Logf("%s: skip %v", pr.name, err)
			continue
		}
		var nCTTS int
		var minOff, maxOff int32
		negCount, total := 0, 0
		walkBoxes(data, 0, len(data), func(typ string, payload []byte) {
			if typ != "ctts" {
				return
			}
			nCTTS++
			for _, o := range parseCtts(payload) {
				total++
				if total == 1 || o < minOff {
					minOff = o
				}
				if o > maxOff {
					maxOff = o
				}
				if o < 0 {
					negCount++
				}
			}
		})
		t.Logf("%s: ctts boxes=%d samples=%d offset min=%d max=%d negative=%d",
			pr.name, nCTTS, total, minOff, maxOff, negCount)
	}
}

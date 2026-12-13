package vffmse

import "encoding/binary"

// box 描述一个顶层 MP4 盒的类型与字节区间（[start, end)）。
type box struct {
	typ   string
	start int
	end   int
}

// scanTopBoxes 遍历字节流的顶层 MP4 盒，返回各盒类型与区间。
// 仅解析顶层层级；嵌套盒（moov 内 trak 等）不下钻。size=1 取 64 位 largesize；
// size=0 表示到文件尾。
func scanTopBoxes(data []byte) []box {
	var out []box
	off := 0
	for off+8 <= len(data) {
		size := binary.BigEndian.Uint32(data[off : off+4])
		typ := string(data[off+4 : off+8])
		header := 8
		switch {
		case size == 1: // 64 位扩展长度
			if off+16 > len(data) {
				break
			}
			size = uint32(binary.BigEndian.Uint64(data[off+8 : off+16]))
			header = 16
		case size == 0: // 到文件尾
			size = uint32(len(data) - off)
		}
		if size < uint32(header) || off+int(size) > len(data) {
			break
		}
		out = append(out, box{typ: typ, start: off, end: off + int(size)})
		off += int(size)
	}
	return out
}

// collectBoxes 按给定类型顺序挑选顶层盒，拼接其字节内容返回。
func collectBoxes(data []byte, types ...string) []byte {
	want := make(map[string]bool, len(types))
	for _, t := range types {
		want[t] = true
	}
	var out []byte
	for _, b := range scanTopBoxes(data) {
		if want[b.typ] {
			out = append(out, data[b.start:b.end]...)
		}
	}
	return out
}

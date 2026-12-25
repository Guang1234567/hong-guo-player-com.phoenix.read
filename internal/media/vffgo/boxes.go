package vffgo

import (
	"encoding/binary"
	"io"
)

// mp4Box 描述在原始上游字节缓冲上定位到的一个 MP4 盒；保留盒在文件内的绝对偏移、
// 盒边界与头长度，不做结构体化解析。原样代理链路全程在原始字节缓冲上遍历，不重序列化容器。
type mp4Box struct {
	typ        [4]byte
	offset     uint64
	size       uint64
	headerSize uint64
	uuid       [16]byte
}

func (b mp4Box) payloadOffset() uint64 { return b.offset + b.headerSize }
func (b mp4Box) end() uint64           { return b.offset + b.size }

// payload 返回盒载荷在 buf 中的切片；buf 必须以 baseOffset 为基准对齐。
func (b mp4Box) payload(buf []byte, baseOffset uint64) []byte {
	start := b.payloadOffset() - baseOffset
	end := b.end() - baseOffset
	return buf[start:end]
}

func fourCC(s string) [4]byte {
	return [4]byte{s[0], s[1], s[2], s[3]}
}

// parseBoxHeader 解析 buf[0:] 处的盒头；offset 是 buf 起点在文件内的绝对偏移，
// parentEnd 是父盒（或缓冲）在文件内的结束偏移，用于校验 size=0（延伸到缓冲尾）与越界。
func parseBoxHeader(buf []byte, offset, parentEnd uint64) (mp4Box, error) {
	if len(buf) < 8 {
		return mp4Box{}, io.ErrUnexpectedEOF
	}
	sz32 := binary.BigEndian.Uint32(buf[0:4])
	var typ [4]byte
	copy(typ[:], buf[4:8])
	hdrSize := uint64(8)
	var size uint64
	switch sz32 {
	case 0: // 盒延伸到父盒/缓冲末尾
		size = parentEnd - offset
	case 1: // 64-bit largesize
		if len(buf) < 16 {
			return mp4Box{}, io.ErrUnexpectedEOF
		}
		size = binary.BigEndian.Uint64(buf[8:16])
		hdrSize = 16
	default:
		size = uint64(sz32)
	}
	var uuid [16]byte
	if typ == fourCC("uuid") {
		if uint64(len(buf)) < hdrSize+16 {
			return mp4Box{}, io.ErrUnexpectedEOF
		}
		copy(uuid[:], buf[hdrSize:hdrSize+16])
		hdrSize += 16
	}
	if size < hdrSize || offset > parentEnd || size > parentEnd-offset {
		return mp4Box{}, io.ErrUnexpectedEOF
	}
	return mp4Box{
		typ:        typ,
		offset:     offset,
		size:       size,
		headerSize: hdrSize,
		uuid:       uuid,
	}, nil
}

// parseBoxes 顺序遍历 buf 内的同级盒，baseOffset 为 buf 起点在文件内的绝对偏移。
func parseBoxes(buf []byte, baseOffset uint64) ([]mp4Box, error) {
	var out []mp4Box
	parentEnd := baseOffset + uint64(len(buf))
	pos := uint64(0)
	for pos+8 <= uint64(len(buf)) {
		b, err := parseBoxHeader(buf[pos:], baseOffset+pos, parentEnd)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
		pos += b.size
	}
	return out, nil
}

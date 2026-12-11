package mp4box

import (
	"bytes"
	"encoding/binary"
)

// WriteBox 拼装一个普通盒：8 字节盒头（size + type）+ 各子盒字节依次拼接。
func WriteBox(b *bytes.Buffer, typ string, children ...[]byte) {
	var bodyLen int
	for _, c := range children {
		bodyLen += len(c)
	}
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(8+bodyLen))
	copy(hdr[4:8], typ)
	b.Write(hdr[:])
	for _, c := range children {
		b.Write(c)
	}
}

// WriteFullBox 拼装一个 FullBox：在普通盒体前插入 4 字节 version/flags。
func WriteFullBox(b *bytes.Buffer, typ string, ver byte, flags uint32, children ...[]byte) {
	var vf [4]byte
	vf[0] = ver
	vf[1] = byte(flags >> 16)
	vf[2] = byte(flags >> 8)
	vf[3] = byte(flags)
	WriteBox(b, typ, append([][]byte{vf[:]}, children...)...)
}

// PutU32 在 buf[off:] 写入大端 32 位无符号整数。
func PutU32(buf []byte, off int, v uint32) { binary.BigEndian.PutUint32(buf[off:], v) }

// PutI32 在 buf[off:] 写入大端 32 位有符号整数（按无符号位模式落位）。
func PutI32(buf []byte, off int, v int32) { binary.BigEndian.PutUint32(buf[off:], uint32(v)) }

// PutU64 在 buf[off:] 写入大端 64 位无符号整数。
func PutU64(buf []byte, off int, v uint64) { binary.BigEndian.PutUint64(buf[off:], v) }

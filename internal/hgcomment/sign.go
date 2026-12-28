package hgcomment

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/bits"
	"strconv"
)

var (
	fqArgusSecret = mustDecodeHex("ac1adaae95a7af94a5114ab3b3a97dd80050aa0a39314c40528caec95256c28c")
	fqArgusMask   = mustDecodeHex("d04ffdffd04ffdff")
	fqArgusHead   = mustDecodeHex("a6e783ee7001100918")
	fqArgusTail   = mustDecodeHex("567b")
	fqArgusPrefix = mustDecodeHex("3ccc")
	fqArgusSalt   = mustDecodeHex("3ccc567b")
	fqGorgonConst = mustDecodeHex("00010704")
)

const fqSimonSeed uint64 = 0x3dc94c3a046d678b

func mustDecodeHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// fqCommentSignHeaders 组装评论请求所需的 Argus/Gorgon/Ladon/Khronos 签名头。
func fqCommentSignHeaders(query string, nowMs int64, nonce []byte) map[string]string {
	ts := nowMs / 1000
	return map[string]string{
		"X-Gorgon":        fqSignGorgon(query, ts, nonce),
		"X-Khronos":       strconv.FormatInt(ts, 10),
		"X-SS-Req-Ticket": strconv.FormatInt(nowMs, 10),
		"X-SS-STUB":       "",
		"X-Argus":         fqSignArgus(query, ts, nonce),
		"X-Ladon":         fqSignLadon(ts, nonce[2:6]),
	}
}

func fqSignGorgon(query string, ts int64, nonce []byte) string {
	first := byte(((int(nonce[0])%7 + 1) << 5) & 0xff)
	second := byte(0xe0 | (nonce[1] & 0x0f))

	var input [20]byte
	qmd5 := md5.Sum([]byte(query))
	copy(input[0:4], qmd5[0:4])
	copy(input[12:16], fqGorgonConst)
	binaryPutUint32BE(input[16:20], uint32(ts))

	key := [8]byte{0x4a, 0, 0x16, second, 0x47, 0x6c, 0, first}
	var box [256]byte
	for i := range box {
		box[i] = byte(i)
	}
	var j byte
	for i := range box {
		j = byte(int(j) + int(box[i]) + int(key[i%8]))
		box[i] = box[j]
	}
	j = 0
	for n := range input {
		i := byte(n + 1)
		j = byte(int(j) + int(box[i]))
		box[i] = box[j]
		input[n] ^= box[byte(int(box[i])+int(box[j]))]
	}
	for i := range input {
		v := input[i]
		swapped := (v << 4) | (v >> 4)
		next := input[(i+1)%len(input)]
		input[i] = bits.Reverse8(swapped^next) ^ 0xeb
	}

	var out [26]byte
	out[0] = 0x84
	out[1] = 0x04
	out[2] = first
	out[3] = second
	copy(out[6:], input[:])
	return hex.EncodeToString(out[:])
}

func fqSignLadon(ts int64, salt []byte) string {
	buf := make([]byte, 0, len(salt)+4)
	buf = append(buf, salt...)
	buf = append(buf, "8662"...)
	sum := md5.Sum(buf)
	ascii := []byte(hex.EncodeToString(sum[:]))

	queue := [2]uint64{
		binaryLEUint64(ascii[16:24]),
		binaryLEUint64(ascii[24:32]),
	}
	qHead := 0
	var qBuf []uint64
	qBuf = append(qBuf, queue[0], queue[1])
	left := binaryLEUint64(ascii[0:8])
	right := binaryLEUint64(ascii[8:16])

	var keys [34]uint64
	for i := range keys {
		keys[i] = left
		next := (bits.RotateLeft64(right, -8) + left) ^ uint64(i)
		qBuf = append(qBuf, next)
		left = next ^ bits.RotateLeft64(left, 3)
		right = qBuf[qHead]
		qHead++
	}

	plain := pkcs7Pad([]byte(fmt.Sprintf("%d-1611921764-3019", ts)), 16)
	out := make([]byte, 0, len(salt)+len(plain))
	out = append(out, salt...)
	for at := 0; at < len(plain); at += 16 {
		a := binaryLEUint64(plain[at : at+8])
		b := binaryLEUint64(plain[at+8 : at+16])
		for _, k := range keys {
			b = k ^ (a + bits.RotateLeft64(b, -8))
			a = b ^ bits.RotateLeft64(a, 3)
		}
		var blk [16]byte
		binaryPutUint64LE(blk[0:8], a)
		binaryPutUint64LE(blk[8:16], b)
		out = append(out, blk[:]...)
	}
	return base64.StdEncoding.EncodeToString(out)
}

func fqSignArgus(query string, ts int64, nonce []byte) string {
	randomVal := uint64(binaryLEUint32(nonce[6:10]))
	var nested protoBuf
	nested.varint(1, uint64(2+(int(nonce[10])%49)*2))
	nested.varint(2, 1388734)
	nested.varint(3, 1388734)
	nested.varint(4, 1388734)

	zero16 := make([]byte, 16)
	sm3Zero := sm3Sum(zero16)
	sm3Query := sm3Sum([]byte(query))

	var msg protoBuf
	msg.varint(1, 0x40401252)
	msg.varint(2, 2)
	msg.varint(3, randomVal)
	msg.bytes(4, []byte("3019"))
	msg.bytes(6, []byte("1611921764"))
	msg.bytes(7, []byte("6.8.1.32"))
	msg.bytes(8, []byte("v04.07.01-ml-android"))
	msg.varint(9, 135135744)
	msg.bytes(10, make([]byte, 8))
	msg.varint(12, uint64(ts)*2)
	msg.bytes(13, sm3Zero[:6])
	msg.bytes(14, sm3Query[:6])
	msg.bytes(15, nested.buf)
	msg.bytes(20, []byte("none"))
	msg.varint(21, 738)

	deriveInput := make([]byte, 0, len(fqArgusSecret)*2+len(fqArgusSalt))
	deriveInput = append(deriveInput, fqArgusSecret...)
	deriveInput = append(deriveInput, fqArgusSalt...)
	deriveInput = append(deriveInput, fqArgusSecret...)
	derived := sm3Sum(deriveInput)

	var keys [72]uint64
	for i := 0; i < 4; i++ {
		keys[i] = binaryLEUint64(derived[i*8 : i*8+8])
	}
	for i := 4; i < 72; i++ {
		x := bits.RotateLeft64(keys[i-1], -3) ^ keys[i-3]
		keys[i] = (^keys[i-4]) ^ x ^ bits.RotateLeft64(x, -1) ^ ((fqSimonSeed >> ((i - 4) % 62)) & 1) ^ 3
	}

	blocks := pkcs7Pad(msg.buf, 16)
	enc := make([]byte, 0, len(blocks))
	for at := 0; at < len(blocks); at += 16 {
		a := binaryLEUint64(blocks[at : at+8])
		b := binaryLEUint64(blocks[at+8 : at+16])
		for _, k := range keys {
			next := a ^ (bits.RotateLeft64(b, 1) & bits.RotateLeft64(b, 8)) ^ bits.RotateLeft64(b, 2) ^ k
			a = b
			b = next
		}
		var blk [16]byte
		binaryPutUint64LE(blk[0:8], a)
		binaryPutUint64LE(blk[8:16], b)
		enc = append(enc, blk[:]...)
	}

	joined := make([]byte, len(fqArgusMask)+len(enc))
	copy(joined, fqArgusMask)
	for i, b := range enc {
		joined[len(fqArgusMask)+i] = b ^ fqArgusMask[i%8]
	}
	for i, j := 0, len(joined)-1; i < j; i, j = i+1, j-1 {
		joined[i], joined[j] = joined[j], joined[i]
	}

	container := make([]byte, 0, len(fqArgusHead)+len(joined)+len(fqArgusTail))
	container = append(container, fqArgusHead...)
	container = append(container, joined...)
	container = append(container, fqArgusTail...)

	aesKey := md5.Sum(fqArgusSecret[0:16])
	aesIV := md5.Sum(fqArgusSecret[16:32])
	blkCipher, err := aes.NewCipher(aesKey[:])
	if err != nil {
		return ""
	}
	padded := pkcs7Pad(container, aes.BlockSize)
	ciphertext := make([]byte, len(padded))
	cipher.NewCBCEncrypter(blkCipher, aesIV[:]).CryptBlocks(ciphertext, padded)

	final := make([]byte, 0, len(fqArgusPrefix)+len(ciphertext))
	final = append(final, fqArgusPrefix...)
	final = append(final, ciphertext...)
	return base64.StdEncoding.EncodeToString(final)
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - len(data)%blockSize
	out := make([]byte, len(data)+pad)
	copy(out, data)
	for i := len(data); i < len(out); i++ {
		out[i] = byte(pad)
	}
	return out
}

type protoBuf struct {
	buf []byte
}

func (p *protoBuf) varint(tag uint64, v uint64) {
	p.rawVarint(tag << 3)
	p.rawVarint(v)
}

func (p *protoBuf) bytes(tag uint64, b []byte) {
	p.rawVarint((tag << 3) | 2)
	p.rawVarint(uint64(len(b)))
	p.buf = append(p.buf, b...)
}

func (p *protoBuf) rawVarint(v uint64) {
	for v >= 0x80 {
		p.buf = append(p.buf, byte(v&0x7f)|0x80)
		v >>= 7
	}
	p.buf = append(p.buf, byte(v))
}

// --- 小端 / 大端辅助（标准库 binary 不可用时直接手写，保持签名位序一致） ---

func binaryLEUint64(b []byte) uint64 {
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

func binaryLEUint32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func binaryPutUint64LE(b []byte, v uint64) {
	b[0] = byte(v)
	b[1] = byte(v >> 8)
	b[2] = byte(v >> 16)
	b[3] = byte(v >> 24)
	b[4] = byte(v >> 32)
	b[5] = byte(v >> 40)
	b[6] = byte(v >> 48)
	b[7] = byte(v >> 56)
}

func binaryPutUint32BE(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}

// sm3Sum implements GB/T 32905-2016 (SM3 cryptographic hash).
func sm3Sum(data []byte) [32]byte {
	iv := [8]uint32{
		0x7380166f, 0x4914b2b9, 0x172442d7, 0xda8a0600,
		0xa96f30bc, 0x163138aa, 0xe38dee4d, 0xb0fb0e4e,
	}
	bitLen := uint64(len(data)) * 8
	padZeros := (56 - (len(data)+1)%64 + 64) % 64
	padded := make([]byte, len(data)+1+padZeros+8)
	copy(padded, data)
	padded[len(data)] = 0x80
	binaryBigEndianPutUint64(padded[len(padded)-8:], bitLen)

	var w [68]uint32
	var w1 [64]uint32
	for off := 0; off < len(padded); off += 64 {
		for i := 0; i < 16; i++ {
			w[i] = binaryBigEndianUint32(padded[off+i*4 : off+i*4+4])
		}
		for j := 16; j < 68; j++ {
			x := w[j-16] ^ w[j-9] ^ bits.RotateLeft32(w[j-3], 15)
			w[j] = (x ^ bits.RotateLeft32(x, 15) ^ bits.RotateLeft32(x, 23)) ^ bits.RotateLeft32(w[j-13], 7) ^ w[j-6]
		}
		for j := 0; j < 64; j++ {
			w1[j] = w[j] ^ w[j+4]
		}
		a, b, c, d, e, f, g, h := iv[0], iv[1], iv[2], iv[3], iv[4], iv[5], iv[6], iv[7]
		for j := 0; j < 64; j++ {
			var tj uint32
			if j < 16 {
				tj = 0x79cc4519
			} else {
				tj = 0x7a879d8a
			}
			ss1 := bits.RotateLeft32(bits.RotateLeft32(a, 12)+e+bits.RotateLeft32(tj, j%32), 7)
			ss2 := ss1 ^ bits.RotateLeft32(a, 12)
			var ff, gg uint32
			if j < 16 {
				ff = a ^ b ^ c
				gg = e ^ f ^ g
			} else {
				ff = (a & b) | (a & c) | (b & c)
				gg = (e & f) | (^e & g)
			}
			tt1 := ff + d + ss2 + w1[j]
			tt2 := gg + h + ss1 + w[j]
			d = c
			c = bits.RotateLeft32(b, 9)
			b = a
			a = tt1
			h = g
			g = bits.RotateLeft32(f, 19)
			f = e
			e = tt2 ^ bits.RotateLeft32(tt2, 9) ^ bits.RotateLeft32(tt2, 17)
		}
		iv[0] ^= a
		iv[1] ^= b
		iv[2] ^= c
		iv[3] ^= d
		iv[4] ^= e
		iv[5] ^= f
		iv[6] ^= g
		iv[7] ^= h
	}
	var out [32]byte
	for i, v := range iv {
		binaryBigEndianPutUint32(out[i*4:i*4+4], v)
	}
	return out
}

func binaryBigEndianUint32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func binaryBigEndianPutUint32(b []byte, v uint32) {
	b[0] = byte(v >> 24)
	b[1] = byte(v >> 16)
	b[2] = byte(v >> 8)
	b[3] = byte(v)
}

func binaryBigEndianPutUint64(b []byte, v uint64) {
	b[0] = byte(v >> 56)
	b[1] = byte(v >> 48)
	b[2] = byte(v >> 40)
	b[3] = byte(v >> 32)
	b[4] = byte(v >> 24)
	b[5] = byte(v >> 16)
	b[6] = byte(v >> 8)
	b[7] = byte(v)
}

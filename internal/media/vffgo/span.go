package vffgo

import (
	"crypto/cipher"
	"encoding/binary"
	"sort"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// cencSpan 描述文件内一段连续加密字节。fileStart/fileEnd 为上游文件绝对偏移；
// iv 为本样本初始计数器；encOffsetInSample 是该段在样本 CTR 流内的起始偏移
// （子样本多段时逐段累计，计数器跨段不重置）。
type cencSpan struct {
	fileStart         uint64
	fileEnd           uint64
	iv                [16]byte
	encOffsetInSample uint64
}

// appendSpansFromSample 把一个受保护样本按其 subsample 分段拆成加密 span 追加进 spans。
// sample.IV 为空视为不保护，直接返回；整样本加密（Subsamples 为空）出一条 span；
// 有子样本时按 clear/protected 交替切分，encOff 累计已解密加密字节长度。
func appendSpansFromSample(spans []cencSpan, sample mp4box.Mp4Sample) []cencSpan {
	if sample.Size == 0 || len(sample.IV) == 0 {
		return spans
	}
	var iv [16]byte
	copy(iv[:], sample.IV)

	if len(sample.Subsamples) == 0 {
		return append(spans, cencSpan{
			fileStart:         sample.Offset,
			fileEnd:           sample.Offset + uint64(sample.Size),
			iv:                iv,
			encOffsetInSample: 0,
		})
	}

	pos := sample.Offset
	sampleEnd := sample.Offset + uint64(sample.Size)
	var encOff uint64
	for _, sub := range sample.Subsamples {
		pos += uint64(sub.Clear)
		if pos >= sampleEnd {
			break
		}
		prot := uint64(sub.Encrypted)
		if prot == 0 {
			continue
		}
		end := min(pos+prot, sampleEnd)
		spans = append(spans, cencSpan{
			fileStart:         pos,
			fileEnd:           end,
			iv:                iv,
			encOffsetInSample: encOff,
		})
		encOff += end - pos
		pos = end
	}
	return spans
}

// decryptCENCSpans 在 buf（代表 [fileOffset, fileOffset+len(buf))）上就地解密相交的加密 span。
// clear 段、盒间隙与非加密字节原样透传；spans 按 fileStart 升序，二分定位相交区间。
func decryptCENCSpans(block cipher.Block, buf []byte, fileOffset uint64, spans []cencSpan) {
	if len(spans) == 0 || len(buf) == 0 {
		return
	}
	bufEnd := fileOffset + uint64(len(buf))
	i := sort.Search(len(spans), func(idx int) bool {
		return spans[idx].fileEnd > fileOffset
	})
	for ; i < len(spans); i++ {
		sp := spans[i]
		if sp.fileStart >= bufEnd {
			break
		}
		ovStart := max(fileOffset, sp.fileStart)
		ovEnd := min(bufEnd, sp.fileEnd)
		encPos := sp.encOffsetInSample + (ovStart - sp.fileStart)
		xorCTR(block, buf[ovStart-fileOffset:ovEnd-fileOffset], sp.iv, encPos)
	}
}

// addCounter128 把 128 位计数器按大端加 blocks（低 64 位先加，进位到高 64 位）。
func addCounter128(iv [16]byte, blocks uint64) [16]byte {
	lo := binary.BigEndian.Uint64(iv[8:16])
	newLo := lo + blocks
	binary.BigEndian.PutUint64(iv[8:16], newLo)
	if newLo < lo {
		hi := binary.BigEndian.Uint64(iv[0:8])
		binary.BigEndian.PutUint64(iv[0:8], hi+1)
	}
	return iv
}

// xorCTR 用 AES-128-CTR 流就地异或 data；encPos 为 data 在样本加密流内的起始字节偏移，
// 据此定位计数器块与块内偏移，不要求 data 块对齐。
func xorCTR(block cipher.Block, data []byte, iv [16]byte, encPos uint64) {
	if len(data) == 0 {
		return
	}
	ctr := addCounter128(iv, encPos>>4)
	if off := int(encPos & 15); off != 0 {
		var ks [16]byte
		block.Encrypt(ks[:], ctr[:])
		n := min(16-off, len(data))
		for i := range n {
			data[i] ^= ks[off+i]
		}
		data = data[n:]
		if len(data) == 0 {
			return
		}
		ctr = addCounter128(ctr, 1)
	}
	if len(data) <= 16 {
		var ks [16]byte
		block.Encrypt(ks[:], ctr[:])
		for i := range data {
			data[i] ^= ks[i]
		}
		return
	}
	cipher.NewCTR(block, ctr[:]).XORKeyStream(data, data)
}

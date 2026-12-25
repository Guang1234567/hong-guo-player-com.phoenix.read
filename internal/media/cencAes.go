package media

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// cencDecryptor 后端 CENC-AES-128-CTR 解密器，对齐前端 aesCtr.ts：
// 无 subsample 时整样本按 CTR 流解密；有 subsample 时把所有加密子段拼成连续缓冲，
// 用同一初始计数器连续解密，再按 clear/encrypted 分段回填（与前端 WebCrypto 路径一致）。
type cencDecryptor struct {
	block cipher.Block
}

func newCencDecryptor(keyHex string) (*cencDecryptor, error) {
	key, err := hex.DecodeString(keyHex)
	if err != nil {
		return nil, err
	}
	if len(key) != 16 {
		return nil, errors.New("invalid AES-128 key length")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return &cencDecryptor{block: block}, nil
}

// counter16 把 IV 补齐到 16 字节：IV 占前缀，剩余字节置 0（8 字节 IV 时后 8 位为 0）。
func counter16(iv []byte) []byte {
	counter := make([]byte, 16)
	copy(counter, iv)
	return counter
}

// Decrypt 实现 vmp4.Decryptor 接口，委托内部 decrypt。
func (d *cencDecryptor) Decrypt(sample []byte, iv []byte, subs []mp4box.SubsampleRange) ([]byte, error) {
	return d.decrypt(sample, iv, subs)
}

// Block 暴露底层 AES-128 分组密码，供原样代理通路做 span 级区间 CTR 解密；
// 整样本 Decrypt 路径不受影响。
func (d *cencDecryptor) Block() cipher.Block { return d.block }

// decrypt 解密单个样本；iv 为空时原样返回。subsamples 为 nil/空表示整样本加密。
func (d *cencDecryptor) decrypt(sample []byte, iv []byte, subsamples []SubsampleRange) ([]byte, error) {
	if len(iv) == 0 || len(sample) == 0 {
		return sample, nil
	}
	counter := counter16(iv)

	if len(subsamples) == 0 {
		out := make([]byte, len(sample))
		cipher.NewCTR(d.block, counter).XORKeyStream(out, sample)
		return out, nil
	}

	// 先校验各段边界，避免越界切出垃圾数据。
	off := 0
	encTotal := 0
	for _, sp := range subsamples {
		off += int(sp.Clear)
		if sp.Encrypted > 0 {
			off += int(sp.Encrypted)
			encTotal += int(sp.Encrypted)
		}
	}
	if off > len(sample) {
		return nil, errors.New("subsample ranges exceed sample size")
	}
	if encTotal == 0 {
		return sample, nil
	}

	// 拼连续加密段。
	encBuf := make([]byte, 0, encTotal)
	srcOff := 0
	for _, sp := range subsamples {
		srcOff += int(sp.Clear)
		if sp.Encrypted > 0 {
			encBuf = append(encBuf, sample[srcOff:srcOff+int(sp.Encrypted)]...)
			srcOff += int(sp.Encrypted)
		}
	}
	decBuf := make([]byte, len(encBuf))
	cipher.NewCTR(d.block, counter).XORKeyStream(decBuf, encBuf)

	// 按 clear/encrypted 回填明文。
	out := make([]byte, len(sample))
	srcOff = 0
	encOff := 0
	for _, sp := range subsamples {
		if sp.Clear > 0 {
			copy(out[srcOff:], sample[srcOff:srcOff+int(sp.Clear)])
			srcOff += int(sp.Clear)
		}
		if sp.Encrypted > 0 {
			copy(out[srcOff:], decBuf[encOff:encOff+int(sp.Encrypted)])
			srcOff += int(sp.Encrypted)
			encOff += int(sp.Encrypted)
		}
	}
	return out, nil
}

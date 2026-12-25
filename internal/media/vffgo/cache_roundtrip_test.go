package vffgo

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// zzCtrDecryptor 测试用真实 AES-128-CTR 解密器：实现 Decryptor 接口，
// Block 暴露底层分组密码供原样代理 span 级就地解密测试复用。
type zzCtrDecryptor struct{ block cipher.Block }

func (d zzCtrDecryptor) Decrypt(sample []byte, iv []byte, subs []mp4box.SubsampleRange) ([]byte, error) {
	counter := make([]byte, 16)
	copy(counter, iv)
	out := make([]byte, len(sample))
	cipher.NewCTR(d.block, counter).XORKeyStream(out, sample)
	return out, nil
}

func (d zzCtrDecryptor) Block() cipher.Block { return d.block }

// 确定性回源：按请求区间生成 raw，字节 = (start+i) & 0xff，base=start，total=end+1。
func zzDeterministicFetch() func(ctx context.Context, src Source, start, end int64) ([]byte, int64, int64, error) {
	return func(ctx context.Context, src Source, start, end int64) ([]byte, int64, int64, error) {
		n := end - start + 1
		raw := make([]byte, n)
		for i := range raw {
			raw[i] = byte((start + int64(i)) & 0xff)
		}
		return raw, start, end + 1, nil
	}
}

func zzTestKeyBlock(t *testing.T) cipher.Block {
	t.Helper()
	key := bytes.Repeat([]byte{0x2a}, 16)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	return block
}

package vffgo

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// zzCtrDecryptor 测试用真实 AES-128-CTR 解密器：每样本按 IV 独立起计数器，
// 覆盖命中路径“拼密文 → CTR 解密”往返，而非恒等拷贝。
type zzCtrDecryptor struct{ block cipher.Block }

func (d zzCtrDecryptor) Decrypt(sample []byte, iv []byte, subs []mp4box.SubsampleRange) ([]byte, error) {
	counter := make([]byte, 16)
	copy(counter, iv)
	out := make([]byte, len(sample))
	cipher.NewCTR(d.block, counter).XORKeyStream(out, sample)
	return out, nil
}

// 确定性回源：按请求区间生成 raw，字节 = (start+i) & 0xff，base=start。
func zzDeterministicFetch() func(ctx context.Context, src Source, start, end int64) ([]byte, int64, error) {
	return func(ctx context.Context, src Source, start, end int64) ([]byte, int64, error) {
		n := end - start + 1
		raw := make([]byte, n)
		for i := range raw {
			raw[i] = byte((start + int64(i)) & 0xff)
		}
		return raw, start, nil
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

// 第一遍全 miss 回填，第二遍全命中重读；真实 CTR 解密后两遍明文必须逐字节一致。
func TestZZCacheRoundtripConsistency(t *testing.T) {
	block := zzTestKeyBlock(t)
	src := testSrc("s", "e", "1080p", "hvc1", "key-1")
	be := &fakeBackend{
		fetch: zzDeterministicFetch(),
		dec:   zzCtrDecryptor{block: block},
		logf:  func(format string, args ...any) {},
	}
	m := NewManager(be, t.TempDir(), 0)

	mkIV := func(n byte) []byte { return []byte{n, 2, 3, 4, 5, 6, 7, 8} }
	vs := []VirtualSample{
		{Track: "video", SampleIdx: 0, SrcOffset: 0, Size: 100, IV: mkIV(1)},
		{Track: "video", SampleIdx: 1, SrcOffset: 32700, Size: 100, IV: mkIV(2)}, // 跨 chunk0/1
		{Track: "audio", SampleIdx: 0, SrcOffset: 32768, Size: 30, IV: mkIV(3)},
		{Track: "video", SampleIdx: 2, SrcOffset: 70000, Size: 50, IV: mkIV(4)},
		{Track: "audio", SampleIdx: 1, SrcOffset: 70200, Size: 25, IV: mkIV(5)},
		{Track: "video", SampleIdx: 3, SrcOffset: 1000000, Size: 80, IV: mkIV(6)}, // 大间隙另簇
	}

	plain1, err := m.samplesPlain(context.Background(), src, vs)
	if err != nil {
		t.Fatalf("first pass: %v", err)
	}
	plain2, err := m.samplesPlain(context.Background(), src, vs)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}

	for i, v := range vs {
		if len(plain1[i]) != int(v.Size) || len(plain2[i]) != int(v.Size) {
			t.Fatalf("sample %d len p1=%d p2=%d want %d", i, len(plain1[i]), len(plain2[i]), v.Size)
		}
		if !bytes.Equal(plain1[i], plain2[i]) {
			t.Fatalf("sample %d miss/hit plain mismatch", i)
		}
		// 期望 = 确定性密文经同一 CTR 解密。
		raw := make([]byte, v.Size)
		for j := range raw {
			raw[j] = byte((v.SrcOffset + uint64(j)) & 0xff)
		}
		want := make([]byte, len(raw))
		counter := make([]byte, 16)
		copy(counter, v.IV)
		cipher.NewCTR(block, counter).XORKeyStream(want, raw)
		if !bytes.Equal(plain2[i], want) {
			t.Errorf("sample %d decrypt mismatch", i)
		}
	}
}

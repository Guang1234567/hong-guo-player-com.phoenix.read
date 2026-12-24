package vffgo

import (
	"testing"
)

// buildPressureSamples 构造交错的音视频样本，尺寸贴近真机分布：视频帧 ~2KB、音频包 ~185B，
// SrcOffset 连续累加。vid/aud 为两类样本数量。
func buildPressureSamples(vid, aud int) []VirtualSample {
	vs := make([]VirtualSample, 0, vid+aud)
	off := uint64(0)
	vi, ai := 0, 0
	for i := 0; i < vid+aud; i++ {
		var track string
		var size uint32
		if (i%2 == 0 && vi < vid) || ai >= aud {
			track = "video"
			size = 2048
			vi++
		} else {
			track = "audio"
			size = 185
			ai++
		}
		vs = append(vs, VirtualSample{Track: track, SampleIdx: i, SrcOffset: off, Size: size})
		off += uint64(size)
	}
	return vs
}

func countMem(hits []cacheSource) (mem, miss int) {
	for _, h := range hits {
		if h == srcMem {
			mem++
		} else {
			miss++
		}
	}
	return
}

// 场景 A：未触发淘汰时，重复读与 seek 回跳应全部命中（命中率 100%）。
// 对应真机里浏览器缓冲未遮挡、重复区间回到后端的情形。
func TestZZVffgoPressureRepeatHit(t *testing.T) {
	// 64 MiB 上限，本场景不触发淘汰。
	c := newVffgoCache(t.TempDir(), 64<<20)
	prefix := flowPrefix(testSrc("s", "ep-repeat", "720p", "h264", "key-1"))
	vs := buildPressureSamples(2000, 3000)

	// 首轮：缓存为空，全部 miss。
	_, hits1 := c.CollectCipher(prefix, vs)
	m1, mm1 := countMem(hits1)
	// 模拟簇回源回填全部样本密文。
	for _, v := range vs {
		c.PutCipher(prefix, int64(v.SrcOffset), make([]byte, v.Size))
	}

	// 二轮：全量重读（顺序重播）。
	_, hits2 := c.CollectCipher(prefix, vs)
	m2, mm2 := countMem(hits2)

	// 三轮：seek 回跳，重读前 20%。
	head := vs[:len(vs)/5]
	_, hits3 := c.CollectCipher(prefix, head)
	m3, mm3 := countMem(hits3)

	t.Logf("首轮 miss=%d mem=%d | 二轮全量 mem=%d miss=%d | 回跳前20%% mem=%d miss=%d",
		mm1, m1, m2, mm2, m3, mm3)
	t.Logf("diag: %s", c.diag.snapshot())

	if mm2 != 0 {
		t.Errorf("二轮重复读应有 100%% 命中，miss=%d", mm2)
	}
	if mm3 != 0 {
		t.Errorf("回跳重读应有 100%% 命中，miss=%d", mm3)
	}
}

// 场景 B：单流内小内存上限压力下观察 chunk LRU 淘汰顺序与 warmMiss（淘汰抖动）。
// 验证内层 LRU 只踢最久未用冷段；刚被访问的热段在压力下保留；被踢段再次请求记 warmMiss。
// 注：外层按流整桶淘汰——跨流压力下较旧流的整桶（含其内热 chunk）会被整批回收，
// 属外层流 LRU 的既有取舍，不在本场景断言范围。
func TestZZVffgoPressureEviction(t *testing.T) {
	// 64 KiB 上限，每段 8 个 2KB 视频帧 = 16KB；chunkSize 32 KiB。
	c := newVffgoCache(t.TempDir(), 64<<10)
	prefix := flowPrefix(testSrc("s", "ep-AB", "720p", "h264", "key-1"))

	mk := func(seg int, off uint64) []VirtualSample {
		vs := buildPressureSamples(8, 0)
		for i := range vs {
			vs[i].SrcOffset += off
		}
		return vs
	}
	put := func(vs []VirtualSample) {
		for _, v := range vs {
			c.PutCipher(prefix, int64(v.SrcOffset), make([]byte, v.Size))
		}
	}

	seg0 := mk(0, 0)            // 冷段，最先入列
	seg1 := mk(1, 64<<10)       // 热段，随后被访问
	seg2 := mk(2, 1<<20)
	seg3 := mk(3, 2<<20)
	seg4 := mk(4, 3<<20)
	put(seg0)
	put(seg1)

	// 访问 seg1 使其成为热段（移到内层 LRU 前段）。
	if _, h := c.CollectCipher(prefix, seg1); h[0] != srcMem {
		t.Fatal("seg1 首次回填后应命中")
	}
	// 施压：再灌入三段，把总量顶到 80KB（上限 64KB），触发淘汰。
	put(seg2)
	put(seg3)
	put(seg4)

	// 热段 seg1 应仍在；冷段 seg0 应已被 LRU 优先淘汰。
	_, hSeg1 := c.CollectCipher(prefix, seg1)
	_, hSeg0 := c.CollectCipher(prefix, seg0)
	mem1, _ := countMem(hSeg1)
	mem0, miss0 := countMem(hSeg0)

	t.Logf("压力后 热段seg1 mem=%d/%d | 冷段seg0 mem=%d miss=%d", mem1, len(seg1), mem0, miss0)
	t.Logf("diag: %s", c.diag.snapshot())

	if mem1 != len(seg1) {
		t.Errorf("热段 seg1 被误淘汰：mem=%d/%d", mem1, len(seg1))
	}
	if mem0 == len(seg0) {
		t.Error("冷段 seg0 应先于热段被淘汰，结果仍全驻留")
	}
	if c.diag.evictChunks.Load() == 0 {
		t.Error("压力下应触发 LRU 淘汰")
	}
	// seg0 被踢后再次请求，应记 warmMiss。
	if c.diag.warmMiss.Load() == 0 {
		t.Error("被淘汰冷段再次请求应记 warmMiss")
	}
}

// 场景 C：跨流连刷逼近上限，量化外层按流整桶回收的淘汰面与 warmMiss。
// 模拟连刷多集：A→B→C 顺序灌入、旧流不回看；上限压小迫使外层 LRU 回收最旧流整桶。
// 回看最旧流 A 与最新流 C，统计各自命中与 warmMiss 比例。
func TestZZVffgoPressureCrossFlow(t *testing.T) {
	// 64 KiB 上限；每条流 3 段 × 16KB = 48KB，三流共 144KB，必然触发跨流淘汰。
	c := newVffgoCache(t.TempDir(), 64<<10)

	mkFlow := func(ep string) (string, []VirtualSample) {
		p := flowPrefix(testSrc("s", ep, "720p", "h264", "k-"+ep))
		var all []VirtualSample
		for s := 0; s < 3; s++ {
			vs := buildPressureSamples(8, 0)
			for i := range vs {
				vs[i].SrcOffset += uint64(s) << 20
			}
			all = append(all, vs...)
		}
		return p, all
	}
	fill := func(p string, vs []VirtualSample) {
		for _, v := range vs {
			c.PutCipher(p, int64(v.SrcOffset), make([]byte, v.Size))
		}
	}

	pA, aA := mkFlow("epA")
	pB, aB := mkFlow("epB")
	pC, aC := mkFlow("epC")
	fill(pA, aA)
	fill(pB, aB)
	fill(pC, aC)

	// 回看最旧流 A 与最新流 C（B 不回看，保持中间态）。
	_, hA := c.CollectCipher(pA, aA)
	_, hC := c.CollectCipher(pC, aC)
	memA, missA := countMem(hA)
	memC, missC := countMem(hC)

	warm := c.diag.warmMiss.Load()
	t.Logf("连刷后 最旧流A mem=%d/%d miss=%d | 最新流C mem=%d/%d miss=%d | warmMiss=%d",
		memA, len(aA), missA, memC, len(aC), missC, warm)
	t.Logf("diag: %s", c.diag.snapshot())

	// 最新流 C 刚灌入，应全驻留命中。
	if memC != len(aC) {
		t.Errorf("最新流 C 被误淘汰：mem=%d/%d", memC, len(aC))
	}
	// 最旧流 A 应已被外层 LRU 整批回收（部分或整桶），不应全驻留。
	if memA == len(aA) {
		t.Error("最旧流 A 应被跨流淘汰回收，结果仍全驻留")
	}
	if c.diag.evictChunks.Load() == 0 {
		t.Error("跨流压力下应触发外层流淘汰")
	}
	// A 被回收后回看，缺失样本应记 warmMiss。
	if warm == 0 {
		t.Error("被回收旧流回看应记 warmMiss")
	}
}

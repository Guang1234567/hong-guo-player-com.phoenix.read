package vffgo

import (
	"context"
	"errors"
	"fmt"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/parallel"
)

// errSampleOutOfRange 回源缓冲不足以切出该样本（越界），避免静默截断出垃圾数据。
var errSampleOutOfRange = errors.New("sample out of range")

// vffgoClusterGap 相邻样本源偏移间隙不超过该阈值即并入同一回源簇；上游样本物理
// 连续（间隙为 0），留少量容差覆盖盒对齐空洞，避免为每个小音频包单独打一次 Range。
const vffgoClusterGap uint64 = 64 << 10

// vffgoMiss 批量取明文时一个未命中样本及其在结果切片中的局部下标。
type vffgoMiss struct {
	i  int
	vs VirtualSample
}

// clusterMisses 按上游源偏移把未命中样本聚簇（输入须按源偏移升序）；相邻样本首尾
// 相接或间隙 <= gap 并入同簇，其余另开新簇。
func clusterMisses(missing []vffgoMiss, gap uint64) [][]vffgoMiss {
	var clusters [][]vffgoMiss
	var cur []vffgoMiss
	clusterEnd := uint64(0)
	for _, m := range missing {
		if len(cur) == 0 {
			cur = append(cur, m)
			clusterEnd = m.vs.SrcOffset + uint64(m.vs.Size)
			continue
		}
		if m.vs.SrcOffset <= clusterEnd+gap {
			cur = append(cur, m)
			if e := m.vs.SrcOffset + uint64(m.vs.Size); e > clusterEnd {
				clusterEnd = e
			}
		} else {
			clusters = append(clusters, cur)
			cur = []vffgoMiss{m}
			clusterEnd = m.vs.SrcOffset + uint64(m.vs.Size)
		}
	}
	if len(cur) > 0 {
		clusters = append(clusters, cur)
	}
	return clusters
}

// clusterResult 一次回源簇取回的密文段，以及 Content-Range 对齐后的实际起始偏移。
type clusterResult struct {
	raw  []byte
	base int64
}

// vffgoClusterKey 以剧集 + 回源字节区间作为簇单飞键；仅合并区间完全相同的并发簇，
// 边界略有差异的重叠簇不强行共享（各自回源，影响很小）。
func vffgoClusterKey(series, episode string, start, end uint64) string {
	return fmt.Sprintf("%s/%s/%d-%d", vffgoSafeID(series), vffgoSafeID(episode), start, end)
}

// sliceSampleRange 按实际 Range 起始偏移从回源缓冲中切出单个样本；越界直接报错，
// 避免静默截断出垃圾数据。
func sliceSampleRange(raw []byte, baseStart, offset, size uint64) ([]byte, error) {
	rel := offset - baseStart
	if size == 0 || rel < 0 || rel+size > uint64(len(raw)) {
		return nil, errSampleOutOfRange
	}
	return raw[rel : rel+size], nil
}

// decryptSample 逐样本解密；dec 为 nil（不加密）或样本无 IV 时原样返回密文。
func decryptSample(dec Decryptor, cipher []byte, vs VirtualSample) ([]byte, error) {
	if dec != nil && len(vs.IV) > 0 {
		return dec.Decrypt(cipher, vs.IV, vs.Subs)
	}
	return cipher, nil
}

// samplesPlain 批量取一组样本的解密明文。先查密文 chunk 缓存：命中取密文后逐样本
// 解密；未命中样本按上游源偏移聚簇，簇间受限并发、每簇一次 Range 取回整段密文，
// 整段密文落 chunk 槽后本地逐样本切片解密返回。同区间并发簇经 singleflight 合并到
// 一次回源，其余等待首取者的密文段复用。
func (m *Manager) samplesPlain(ctx context.Context, src Source, vs []VirtualSample) ([][]byte, error) {
	stat := sourceStatFromCtx(ctx)
	var missing []vffgoMiss

	prefix := flowPrefix(src)
	ciphers, hits := m.cache.CollectCipher(prefix, vs)

	dec, err := m.backend.Decryptor(src.KeyHex)
	if err != nil {
		return nil, err
	}

	plain := make([][]byte, len(vs))
	for i := range vs {
		if hits[i] == srcMem {
			p, err := decryptSample(dec, ciphers[i], vs[i])
			if err != nil {
				return nil, err
			}
			plain[i] = p
			stat.add(srcMem)
		} else {
			missing = append(missing, vffgoMiss{i, vs[i]})
		}
	}
	if len(missing) == 0 {
		return plain, nil
	}

	// 聚簇：vs 按源偏移升序排列；相邻样本首尾相接或间隙 <= 阈值并入同簇。
	clusters := clusterMisses(missing, vffgoClusterGap)

	// fillCluster 把整簇密文落 chunk 槽，再切片解密簇内样本；各 goroutine 写入
	// plain 的下标互不重叠，无需互斥。
	fillCluster := func(cl []vffgoMiss, raw []byte, base int64) error {
		m.cache.PutCipher(prefix, base, raw)
		for _, mm := range cl {
			slice, err := sliceSampleRange(raw, uint64(base), mm.vs.SrcOffset, uint64(mm.vs.Size))
			if err != nil {
				return err
			}
			sample, err := decryptSample(dec, slice, mm.vs)
			if err != nil {
				return err
			}
			plain[mm.i] = sample
			stat.add(srcCDN)
		}
		return nil
	}

	eg, gctx := parallel.WithContext(ctx)
	for _, cl := range clusters {
		cl := cl
		eg.Go(func() error {
			start := cl[0].vs.SrcOffset
			last := cl[len(cl)-1].vs
			end := last.SrcOffset + uint64(last.Size) - 1
			key := vffgoClusterKey(src.SeriesID, src.EpisodeID, start, end)

			// 同区间并发只回源一次：首取者占信号量回源，其余等待复用其密文段，
			// 不重复占用回源信号量、不发 Range。
			res, err := m.flight.Do(gctx, key, func() (clusterResult, error) {
				var res clusterResult
				ferr := m.fetchSem.Run(gctx, func() error {
					raw, base, ferr := m.backend.FetchSource(gctx, src, int64(start), int64(end))
					if ferr != nil {
						return ferr
					}
					res = clusterResult{raw: raw, base: base}
					return nil
				})
				return res, ferr
			})
			if err != nil {
				return err
			}
			return fillCluster(cl, res.raw, res.base)
		})
	}
	if err := eg.Wait(); err != nil {
		return nil, err
	}
	return plain, nil
}

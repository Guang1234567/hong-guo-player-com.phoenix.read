package media

import (
	"context"
	"fmt"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/parallel"
)

// vmp4ClusterGap 相邻样本源偏移间隙不超过该阈值即并入同一回源簇；上游样本物理
// 连续（间隙为 0），留少量容差覆盖盒对齐空洞，避免为每个小音频包单独打一次 Range。
const vmp4ClusterGap uint64 = 64 << 10

// vmp4Miss 批量取明文时一个未命中样本及其在结果切片中的局部下标。
type vmp4Miss struct {
	i  int
	vs VirtualSample
}

// clusterMisses 按上游源偏移把未命中样本聚簇（输入须按源偏移升序）；相邻样本首尾
// 相接或间隙 <= gap 并入同簇，其余另开新簇。
func clusterMisses(missing []vmp4Miss, gap uint64) [][]vmp4Miss {
	var clusters [][]vmp4Miss
	var cur []vmp4Miss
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
			cur = []vmp4Miss{m}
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

// vmp4ClusterKey 以剧集 + 回源字节区间作为簇单飞键；仅合并区间完全相同的并发簇，
// 边界略有差异的重叠簇不强行共享（各自回源，影响很小）。
func vmp4ClusterKey(series, episode string, start, end uint64) string {
	return fmt.Sprintf("%s/%s/%d-%d", vmp4SafeID(series), vmp4SafeID(episode), start, end)
}

// vmp4SamplesPlain 批量取一组样本的解密明文。先查二级缓存，命中直接复用；未命中样本
// 按上游源偏移聚簇，簇间受限并发、每簇一次 Range 取回整段密文，本地逐样本切片解密并
// 回填缓存，把冷启动时的 N 次串行上游往返压缩为少量簇请求。同区间并发簇经 singleflight
// 合并到一次回源，其余等待首取者的密文段复用。
func (s *Service) vmp4SamplesPlain(ctx context.Context, entry *streamEntry, vs []VirtualSample) ([][]byte, error) {
	plain := make([][]byte, len(vs))
	stat := vmp4SourceStatFromCtx(ctx)
	var missing []vmp4Miss
	for i := range vs {
		d, src, ok := s.vmp4.peekSource(entry.seriesID, entry.episodeID, vs[i].Track, vs[i].SampleIdx)
		if ok {
			plain[i] = d
			stat.add(src)
		} else {
			missing = append(missing, vmp4Miss{i, vs[i]})
		}
	}
	if len(missing) == 0 {
		return plain, nil
	}

	dec, err := s.decryptorFor(entry.keyHex)
	if err != nil {
		return nil, err
	}

	// 聚簇：vs 按源偏移升序排列；相邻样本首尾相接或间隙 <= 阈值并入同簇。
	clusters := clusterMisses(missing, vmp4ClusterGap)

	// fillCluster 从已回源的密文段切片解密簇内样本，回填缓存与结果切片；
	// 返回首个切片 / 解密错误。各 goroutine 写入 plain 的下标互不重叠，无需互斥。
	fillCluster := func(cl []vmp4Miss, raw []byte, base int64) error {
		for _, m := range cl {
			slice, err := sliceSampleRange(raw, uint64(base), m.vs.SrcOffset, uint64(m.vs.Size))
			if err != nil {
				return err
			}
			var sample []byte
			if dec != nil && len(m.vs.IV) > 0 {
				p, err := dec.decrypt(slice, m.vs.IV, m.vs.Subs)
				if err != nil {
					return err
				}
				sample = p
			} else {
				sample = slice
			}
			s.vmp4.Put(entry.seriesID, entry.episodeID, m.vs.Track, m.vs.SampleIdx, sample)
			plain[m.i] = sample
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
			key := vmp4ClusterKey(entry.seriesID, entry.episodeID, start, end)

			// 同区间并发只回源一次：首取者占信号量回源，其余等待复用其密文段，
			// 不重复占用回源信号量、不发 Range。
			res, err := s.clusterFlight.Do(gctx, key, func() (clusterResult, error) {
				var res clusterResult
				ferr := s.vmp4FetchSem.Run(gctx, func() error {
					raw, base, ferr := s.fetchSourceRange(gctx, entry, int64(start), int64(end))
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

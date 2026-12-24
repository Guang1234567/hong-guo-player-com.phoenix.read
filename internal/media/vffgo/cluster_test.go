package vffgo

import "testing"

func zzMiss(i int, offset, size uint64) vffgoMiss {
	return vffgoMiss{i: i, vs: VirtualSample{SrcOffset: offset, Size: uint32(size)}}
}

func TestZZClusterMisses(t *testing.T) {
	const gap uint64 = 64 << 10

	// 1) 首尾相接的连续样本并入同一簇。
	continuous := []vffgoMiss{
		zzMiss(0, 0, 50),
		zzMiss(1, 50, 40),
		zzMiss(2, 90, 60),
	}
	clusters := clusterMisses(continuous, gap)
	if len(clusters) != 1 {
		t.Fatalf("continuous: want 1 cluster, got %d", len(clusters))
	}
	if len(clusters[0]) != 3 {
		t.Fatalf("continuous: cluster size=%d want 3", len(clusters[0]))
	}

	// 2) 超过阈值的大间隙拆成两簇。
	sparse := []vffgoMiss{
		zzMiss(0, 0, 50),
		zzMiss(1, 50, 40),
		zzMiss(2, 1000000, 40), // 与上一簇间隙约 999910 > gap
	}
	clusters = clusterMisses(sparse, gap)
	if len(clusters) != 2 {
		t.Fatalf("sparse: want 2 clusters, got %d", len(clusters))
	}
	if len(clusters[0]) != 2 || len(clusters[1]) != 1 {
		t.Fatalf("sparse: sizes=%d,%d want 2,1", len(clusters[0]), len(clusters[1]))
	}

	// 3) 间隙在阈值容差内仍并入同簇。
	tight := []vffgoMiss{
		zzMiss(0, 0, 50),
		zzMiss(1, 50+gap, 30), // 间隙恰好 == gap
	}
	clusters = clusterMisses(tight, gap)
	if len(clusters) != 1 {
		t.Fatalf("tight: want 1 cluster, got %d", len(clusters))
	}

	// 4) 单样本自成一簇，且局部下标原样保留。
	one := []vffgoMiss{zzMiss(7, 100, 20)}
	clusters = clusterMisses(one, gap)
	if len(clusters) != 1 || len(clusters[0]) != 1 || clusters[0][0].i != 7 {
		t.Fatalf("single: %+v", clusters)
	}

	// 5) 簇内样本顺序与输入一致（源偏移升序）。
	mixed := []vffgoMiss{
		zzMiss(0, 0, 10),
		zzMiss(1, 10, 10),
		zzMiss(2, 500000, 10),
		zzMiss(3, 500010, 10),
	}
	clusters = clusterMisses(mixed, gap)
	if len(clusters) != 2 {
		t.Fatalf("mixed: want 2 clusters, got %d", len(clusters))
	}
	if clusters[0][0].i != 0 || clusters[0][1].i != 1 {
		t.Fatalf("mixed cluster0 order: %+v", clusters[0])
	}
	if clusters[1][0].i != 2 || clusters[1][1].i != 3 {
		t.Fatalf("mixed cluster1 order: %+v", clusters[1])
	}
}

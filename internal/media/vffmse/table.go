package vffmse

import (
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// frameAnchor 一个视频关键帧在两条时间轴上的锚点（秒）。
//
// 呈现轴 PTS：(Dts + CtsOffset) / timescale，是喂库 seek 入参、续片锚点与前端
// currentTime/buffered 的同口径轴；vffmse 续片链走这条轴。
// 解码轴 DTS：样本表 Dts / timescale，仅用于 fMP4 tfdt / timestampOffset 分片对齐与
// 诊断对照。I 帧作为随机接入点通常 CtsOffset ≈ 0；B 帧重排才产生非零合成偏移。
type frameAnchor struct {
	sampleIndex int
	dtsSec      float64
	ptsSec      float64
	ctsOffset   int32
	isSync      bool
}

// sampleDtsSec 样本 DTS 换算为解码轴秒。
func sampleDtsSec(s mp4box.Mp4Sample, timescale uint32) float64 {
	if timescale == 0 {
		return 0
	}
	return float64(s.Dts) / float64(timescale)
}

// samplePtsSec 样本 PTS 换算为呈现轴秒：PTS = DTS + CtsOffset。
func samplePtsSec(s mp4box.Mp4Sample, timescale uint32) float64 {
	if timescale == 0 {
		return 0
	}
	return float64(int64(s.Dts)+int64(s.CtsOffset)) / float64(timescale)
}

// locateKeyFrame 按呈现轴 PTS 目标秒在静态样本表上做向后定位：取不晚于目标的最近一个
// 关键帧作为落点 hit；next 为其后第一个关键帧（到尾为 nil）。仅用于表内核对 / 探针日志，
// 不决定喂库 seek 入参。遍历按样本表解码序（DTS 序）比较 PTS。表不可用、无视频轨或
// timescale 非法时 ok=false。
func locateKeyFrame(m *mp4box.ParsedMp4, targetPtsSec float64) (hit frameAnchor, next *frameAnchor, ok bool) {
	if m == nil || m.VideoTrack == nil || m.VideoTrack.Timescale == 0 {
		return hit, nil, false
	}
	ts := m.VideoTrack.Timescale
	samples := m.VideoTrack.Samples
	if len(samples) == 0 {
		return hit, nil, false
	}

	targetPts := int64(targetPtsSec * float64(ts))

	// 收集全部关键帧下标（样本表解码序）。
	syncIdx := make([]int, 0, 8)
	for i := range samples {
		if samples[i].IsSync {
			syncIdx = append(syncIdx, i)
		}
	}
	if len(syncIdx) == 0 {
		return hit, nil, false
	}

	// BACKWARD：最后一个 PTS 不晚于目标的关键帧；早于首帧则落首帧。
	hitIdx := syncIdx[0]
	for _, i := range syncIdx {
		pts := int64(samples[i].Dts) + int64(samples[i].CtsOffset)
		if pts <= targetPts {
			hitIdx = i
		} else {
			break
		}
	}

	var nextIdx = -1
	for _, i := range syncIdx {
		if i > hitIdx {
			nextIdx = i
			break
		}
	}

	hit = anchorOf(samples[hitIdx], hitIdx, ts)
	if nextIdx >= 0 {
		n := anchorOf(samples[nextIdx], nextIdx, ts)
		next = &n
	}
	return hit, next, true
}

// anchorOf 由样本构造锚点。
func anchorOf(s mp4box.Mp4Sample, idx int, timescale uint32) frameAnchor {
	return frameAnchor{
		sampleIndex: idx,
		dtsSec:      sampleDtsSec(s, timescale),
		ptsSec:      samplePtsSec(s, timescale),
		ctsOffset:   s.CtsOffset,
		isSync:      s.IsSync,
	}
}

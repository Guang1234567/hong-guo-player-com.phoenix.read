package dual_buf_global_go

import (
	"context"
	"errors"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// errSampleOutOfRange 回源缓冲不足以切出该样本（越界），避免静默截断出垃圾数据。
var errSampleOutOfRange = errors.New("sample out of range")

// placedSegment 一次 play 请求定位出的双轨样本区间与下一关键帧锚点。
type placedSegment struct {
	vSamples []mp4box.Mp4Sample
	aSamples []mp4box.Mp4Sample

	nextKeyPtsSec float64 // 下一视频关键帧呈现轴 PTS 秒；到尾为 -1
	nextKeyTick   int64   // 下一视频关键帧 PTS 原始刻度（视频 timescale）；到尾为 -1
}

// samplePtsTick 样本呈现轴 PTS 刻度：PTS = Dts + CtsOffset（轨 timescale 内）。
func samplePtsTick(s mp4box.Mp4Sample) int64 {
	return int64(s.Dts) + int64(s.CtsOffset)
}

// locateKeyFrame 按 seek 入参在静态视频样本表上 BACKWARD 定位落点关键帧：
//   - seekTick ≥ 0：续片锚点（上一片回传的下一关键帧 PTS 无损刻度），先精确匹配，否则落到
//     PTS 不大于刻度的最近关键帧；
//   - 否则 seekPts ≥ 0：起播/拖拽呈现秒，换算视频 timescale 刻度后 BACKWARD；
//   - 两者都缺：落首帧。
//
// 返回落点下标、其后第一个关键帧下标（到尾为 -1）。
func locateKeyFrame(video *mp4box.ParsedTrack, seekPts float64, seekTick int64) (hit, nextKey int) {
	samples := video.Samples
	ts := video.Timescale

	syncIdx := make([]int, 0, 8)
	for i := range samples {
		if samples[i].IsSync || i == 0 {
			syncIdx = append(syncIdx, i)
		}
	}
	hit = syncIdx[0]

	switch {
	case seekTick >= 0:
		for _, i := range syncIdx {
			t := samplePtsTick(samples[i])
			if t == seekTick {
				hit = i
				goto found
			}
			if t <= seekTick {
				hit = i
			}
		}
	case seekPts >= 0 && ts > 0:
		target := int64(seekPts * float64(ts))
		for _, i := range syncIdx {
			if samplePtsTick(samples[i]) <= target {
				hit = i
			} else {
				break
			}
		}
	}

found:
	nextKey = -1
	for _, i := range syncIdx {
		if i > hit {
			nextKey = i
			break
		}
	}
	return hit, nextKey
}

// placeSegment 定位本片双轨样本区间：视频从落点关键帧到下一关键帧前；音频按视频段首末
// 时间对齐游标，避免续片重复前段音频样本。
func placeSegment(m *mp4box.ParsedMp4, seekPts float64, seekTick int64) (placedSegment, bool) {
	if m == nil || m.VideoTrack == nil || len(m.VideoTrack.Samples) == 0 {
		return placedSegment{}, false
	}
	video := m.VideoTrack
	hit, nextKey := locateKeyFrame(video, seekPts, seekTick)

	vEnd := len(video.Samples)
	if nextKey >= 0 {
		vEnd = nextKey
	}
	vSamples := video.Samples[hit:vEnd]

	seg := placedSegment{
		vSamples:      vSamples,
		nextKeyPtsSec: -1,
		nextKeyTick:   -1,
	}

	// 下一关键帧锚点（呈现轴 PTS）。
	if nextKey >= 0 {
		n := video.Samples[nextKey]
		seg.nextKeyTick = samplePtsTick(n)
		if video.Timescale > 0 {
			seg.nextKeyPtsSec = float64(seg.nextKeyTick) / float64(video.Timescale)
		}
	}

	// 音频按视频段首末时间对齐。
	if m.AudioTrack != nil && len(m.AudioTrack.Samples) > 0 {
		aSamples := m.AudioTrack.Samples
		aTs := m.AudioTrack.Timescale
		vTs := video.Timescale
		startSec := 0.0
		endSec := 0.0
		if vTs > 0 {
			startSec = float64(vSamples[0].Dts) / float64(vTs)
			last := vSamples[len(vSamples)-1]
			endSec = float64(last.Dts+uint64(last.Duration)) / float64(vTs)
		}
		aStart, aEnd := 0, 0
		if aTs > 0 {
			for aStart < len(aSamples) && float64(aSamples[aStart].Dts)/float64(aTs) < startSec {
				aStart++
			}
			aEnd = aStart
			for aEnd < len(aSamples) && float64(aSamples[aEnd].Dts)/float64(aTs) < endSec {
				aEnd++
			}
		}
		seg.aSamples = aSamples[aStart:aEnd]
	}
	return seg, true
}

// sliceSampleRange 按实际 Range 起始偏移从回源缓冲切出单个样本；越界直接报错。
func sliceSampleRange(raw []byte, baseStart, offset, size uint64) ([]byte, error) {
	rel := offset - baseStart
	if size == 0 || rel < 0 || rel+size > uint64(len(raw)) {
		return nil, errSampleOutOfRange
	}
	return raw[rel : rel+size], nil
}

// plainPayloads 取一轨本片样本的解密明文：按样本覆盖区间一次 Range 回源密文，逐样本切片，
// 加密轨且解密器可用、样本带 IV 时走 CENC 解密，否则原样返回密文切片。首期不做样本明文
// 二级缓存（每片现取），重复回源留待真机观察后再挂缓存。
func (m *Manager) plainPayloads(
	ctx context.Context,
	src Source,
	track *mp4box.ParsedTrack,
	samples []mp4box.Mp4Sample,
) ([][]byte, error) {
	payloads := make([][]byte, len(samples))
	if len(samples) == 0 {
		return payloads, nil
	}

	minOff := samples[0].Offset
	maxOff := samples[0].Offset + uint64(samples[0].Size)
	for _, s := range samples[1:] {
		if s.Offset < minOff {
			minOff = s.Offset
		}
		if off := s.Offset + uint64(s.Size); off > maxOff {
			maxOff = off
		}
	}

	raw, baseStart, err := m.backend.FetchSource(ctx, src, int64(minOff), int64(maxOff-1))
	if err != nil {
		return nil, err
	}

	dec, err := m.backend.Decryptor(src.KeyHex)
	if err != nil {
		return nil, err
	}

	for i, s := range samples {
		slice, err := sliceSampleRange(raw, uint64(baseStart), s.Offset, uint64(s.Size))
		if err != nil {
			return nil, err
		}
		if track.Encrypted && dec != nil && len(s.IV) > 0 {
			plain, err := dec.Decrypt(slice, s.IV, s.Subsamples)
			if err != nil {
				return nil, err
			}
			payloads[i] = plain
		} else {
			payloads[i] = slice
		}
	}
	return payloads, nil
}

package vffgo

import (
	"sort"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// 阶段 1：虚拟可寻址 MP4（方案 B）的文件布局模型。
//
// 对外伪装成一个完整明文渐进 MP4，固定三段：
//
//	[ftyp][moov（双轨完整样本表，阶段 2 生成）][mdat（全部明文样本，按上游物理顺序排列）]
//
// 本文件只负责：合并双轨全局序列、按上游偏移排序、计算样本在 mdat payload 内的
// 相对偏移、汇总各段长度，并提供 Range → 样本集合的映射。moov 字节由阶段 2 生成，
// 生成后通过 SetMoovSize 回填样本的虚拟文件绝对偏移。

const (
	// ftyp 盒：8 字节盒头 + 20 字节兼容品牌载荷，对齐上游 ftyp（实测 size=28）。
	ftypBoxSize = 28
	// mdat 盒头：8 字节（size + 'mdat'），样本 payload 紧随其后。
	mdatHeaderSize = 8
)

// VirtualSample 全局序列中的一个样本（视频帧或音频包）。
type VirtualSample struct {
	Track     string // "video" | "audio"
	TrackID   uint32
	SampleIdx int    // 轨内样本下标
	SrcOffset uint64 // 上游密文文件内绝对偏移（回源取密文用）
	Size      uint32 // 样本字节数（CTR 解密等长，明文大小一致）
	IV        []byte
	Subs      []mp4box.SubsampleRange
	Dts       uint64
	CtsOffset int32
	Duration  uint32
	IsSync    bool

	// RelOffset 样本在 mdat payload 内的相对偏移（Build 时确定）。
	RelOffset uint64
	// VirtOffset 样本在虚拟明文文件内的绝对偏移（SetMoovSize 后回填）。
	VirtOffset uint64
}

// VirtualLayout 虚拟 MP4 三段布局与全局样本序列。
type VirtualLayout struct {
	Samples []VirtualSample // 按 VirtOffset/RelOffset 升序，保留上游交错顺序

	FtypSize  uint64
	MoovSize  uint64 // 阶段 2 生成 moov 后回填
	MdatHdr   uint64
	MdatBytes uint64 // 全部样本 Size 之和（payload，不含 mdat 盒头）

	videoPos map[int]int
	audioPos map[int]int
}

// BuildVirtualLayout 从已解析的双轨样本表构建全局布局。样本按上游文件绝对偏移
// 升序排列（稳定排序，保留音视频交错顺序），并累算出 mdat payload 内相对偏移。
func BuildVirtualLayout(m *mp4box.ParsedMp4) *VirtualLayout {
	l := &VirtualLayout{
		FtypSize: ftypBoxSize,
		MdatHdr:  mdatHeaderSize,
		videoPos: map[int]int{},
		audioPos: map[int]int{},
	}

	var cands []VirtualSample
	if m.VideoTrack != nil {
		for i, s := range m.VideoTrack.Samples {
			cands = append(cands, VirtualSample{
				Track: "video", TrackID: m.VideoTrack.ID, SampleIdx: i,
				SrcOffset: s.Offset, Size: s.Size, IV: s.IV, Subs: s.Subsamples,
				Dts: s.Dts, CtsOffset: s.CtsOffset, Duration: s.Duration, IsSync: s.IsSync,
			})
		}
	}
	if m.AudioTrack != nil {
		for i, s := range m.AudioTrack.Samples {
			cands = append(cands, VirtualSample{
				Track: "audio", TrackID: m.AudioTrack.ID, SampleIdx: i,
				SrcOffset: s.Offset, Size: s.Size, IV: s.IV, Subs: s.Subsamples,
				Dts: s.Dts, CtsOffset: s.CtsOffset, Duration: s.Duration, IsSync: s.IsSync,
			})
		}
	}

	sort.SliceStable(cands, func(a, b int) bool { return cands[a].SrcOffset < cands[b].SrcOffset })

	var rel uint64
	for i := range cands {
		cands[i].RelOffset = rel
		rel += uint64(cands[i].Size)
		l.Samples = append(l.Samples, cands[i])
	}
	l.MdatBytes = rel

	for i := range l.Samples {
		switch l.Samples[i].Track {
		case "video":
			l.videoPos[l.Samples[i].SampleIdx] = i
		case "audio":
			l.audioPos[l.Samples[i].SampleIdx] = i
		}
	}
	return l
}

// MdatPayloadBase mdat payload（第一个样本）在虚拟文件内的绝对偏移。
func (l *VirtualLayout) MdatPayloadBase() uint64 {
	return l.FtypSize + l.MoovSize + l.MdatHdr
}

// SetMoovSize 回填 moov 长度，并据此计算每个样本的虚拟文件绝对偏移。
// 须在阶段 2 生成 moov、拿到其真实字节长度后调用。
func (l *VirtualLayout) SetMoovSize(moovSize uint64) {
	l.MoovSize = moovSize
	base := l.MdatPayloadBase()
	for i := range l.Samples {
		l.Samples[i].VirtOffset = base + l.Samples[i].RelOffset
	}
}

// TotalBytes 虚拟文件总字节数（moov 长度回填后为真实值）。
func (l *VirtualLayout) TotalBytes() uint64 {
	return l.FtypSize + l.MoovSize + l.MdatHdr + l.MdatBytes
}

// ByTrack 按轨内下标取样本；越界或不存在返回 nil。
func (l *VirtualLayout) ByTrack(track string, idx int) *VirtualSample {
	pos, ok := l.videoPos[idx]
	if track == "audio" {
		pos, ok = l.audioPos[idx]
	}
	if !ok {
		return nil
	}
	return &l.Samples[pos]
}

// SamplesInRange 返回虚拟文件区间 [lo, hi) 覆盖到的样本在 Samples 中的下标
// （含部分重叠的首尾样本）。样本按 VirtOffset 升序，可提前 break。
func (l *VirtualLayout) SamplesInRange(lo, hi uint64) []int {
	var out []int
	for i := range l.Samples {
		s := &l.Samples[i]
		end := s.VirtOffset + uint64(s.Size)
		if end <= lo {
			continue
		}
		if s.VirtOffset >= hi {
			break
		}
		out = append(out, i)
	}
	return out
}

// TrackSampleCount 返回指定轨的样本数。
func (l *VirtualLayout) TrackSampleCount(track string) int {
	if track == "video" {
		return len(l.videoPos)
	}
	return len(l.audioPos)
}

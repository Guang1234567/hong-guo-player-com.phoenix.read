package vffgo

import (
	"bytes"

	mp4 "github.com/Eyevinn/mp4ff/mp4"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// 阶段 2：明文渐进 MP4 的 moov 生成器（mp4ff 盒构造 + Encode）。
//
// 与 fMP4 init 段不同，渐进 moov 携带真实完整样本表：
// stts / stsc / stsz / stco（以及按需 ctts / stss），sample entry 已是剥离 sinf 的
// 明文描述，不含 mvex/trex。stco 偏移取布局回填后的虚拟文件绝对偏移。
//
// 盒构造分工：
//   - 上游原始整盒字节（mvhd/tkhd/mdhd/hdlr/vmhd/smhd/stsd）剥头后包成 UnknownBox，
//     payload 原样保留，不做结构体重解析；
//   - 新编样本表盒（stts/stsc/stsz/stco/ctts/stss）用 mp4ff 结构体填充字段后 Encode。
//
// 容器盒字段引用（Tkhd/Mdia/Stbl 等）仅用于解析期访问，Encode 只遍历 Children；
// 原始盒类型与库结构体不同，直接挂到 Children，绕过 AddChild 的类型断言。

// BuildProgressiveMoov 生成明文渐进 moov。
// 布局尚未回填 moov 长度时，先生成一次占位版本量出 moov 字节长度，
// SetMoovSize 回填样本绝对偏移后，再生成最终版本（stco 条目定长，两次长度一致）。
func BuildProgressiveMoov(m *mp4box.ParsedMp4, layout *VirtualLayout) []byte {
	if layout.MoovSize == 0 {
		probe := buildMoov(m, layout)
		layout.SetMoovSize(uint64(len(probe)))
	}
	return buildMoov(m, layout)
}

func buildMoov(m *mp4box.ParsedMp4, layout *VirtualLayout) []byte {
	moov := mp4.NewMoovBox()
	if len(m.MvhdBox) > 0 {
		moov.Children = append(moov.Children, rawBox(m.MvhdBox))
	}
	if m.VideoTrack != nil {
		moov.Children = append(moov.Children, buildTrak(m.VideoTrack, layout, "video"))
	}
	if m.AudioTrack != nil {
		moov.Children = append(moov.Children, buildTrak(m.AudioTrack, layout, "audio"))
	}
	return encodeBox(moov)
}

func buildTrak(t *mp4box.ParsedTrack, layout *VirtualLayout, kind string) mp4.Box {
	stbl := mp4.NewStblBox()
	stbl.Children = append(stbl.Children,
		rawBox(t.CleanStsdBox),
		buildStts(t),
		buildStsc(),
		buildStsz(t),
		buildStco(t, layout, kind),
	)
	if ctts := buildCtts(t); ctts != nil {
		stbl.Children = append(stbl.Children, ctts)
	}
	if stss := buildStss(t); stss != nil {
		stbl.Children = append(stbl.Children, stss)
	}

	// dinf + 自引用 dref（url flags=1，与 fMP4 init 段一致）。
	dinf := &mp4.DinfBox{}
	dinf.Children = append(dinf.Children, mp4.CreateDref())

	minf := mp4.NewMinfBox()
	minf.Children = append(minf.Children, rawBox(t.MediaHeaderBox), dinf, stbl)

	mdia := mp4.NewMdiaBox()
	mdia.Children = append(mdia.Children, rawBox(t.MdhdBox), rawBox(t.HdlrBox), minf)

	trak := mp4.NewTrakBox()
	trak.Children = append(trak.Children, rawBox(t.TkhdBox), mdia)
	return trak
}

// rawBox 把上游整盒字节剥掉盒头，包成 UnknownBox 原样保留 payload。
// 盒头用 mp4ff DecodeHeader 识别 8/16 字节头；解析失败时退回取字节内联类型。
func rawBox(raw []byte) mp4.Box {
	if len(raw) < 8 {
		return mp4.CreateUnknownBox("free", uint64(len(raw)), raw)
	}
	hdr, err := mp4.DecodeHeader(bytes.NewReader(raw))
	if err != nil {
		return mp4.CreateUnknownBox(string(raw[4:8]), uint64(len(raw)), raw[8:])
	}
	return mp4.CreateUnknownBox(hdr.Name, uint64(len(raw)), raw[hdr.Hdrlen:])
}

func encodeBox(b mp4.Box) []byte {
	var buf bytes.Buffer
	if err := b.Encode(&buf); err != nil {
		return nil
	}
	return buf.Bytes()
}

// buildStts 每样本一条目，sample_count=1，delta=样本时长。
func buildStts(t *mp4box.ParsedTrack) *mp4.SttsBox {
	n := len(t.Samples)
	b := &mp4.SttsBox{
		SampleCount:     make([]uint32, n),
		SampleTimeDelta: make([]uint32, n),
	}
	for i, s := range t.Samples {
		b.SampleCount[i] = 1
		b.SampleTimeDelta[i] = s.Duration
	}
	return b
}

// buildStsc 每样本归属一个 chunk：单条目 first_chunk=1、samples_per_chunk=1。
func buildStsc() *mp4.StscBox {
	b := &mp4.StscBox{}
	_ = b.AddEntry(1, 1, 1) // sample_description_index=1
	return b
}

// buildStsz 每样本大小（sample_size=0 表示变长）。
func buildStsz(t *mp4box.ParsedTrack) *mp4.StszBox {
	sizes := make([]uint32, len(t.Samples))
	for i, s := range t.Samples {
		sizes[i] = s.Size
	}
	return &mp4.StszBox{
		SampleUniformSize: 0,
		SampleNumber:      uint32(len(t.Samples)),
		SampleSize:        sizes,
	}
}

// buildStco 每样本一个 chunk，偏移取布局回填后的虚拟文件绝对偏移。
// 当前产物远小于 4GB，使用 32 位 stco；若将来超 4GB 需改 co64。
func buildStco(t *mp4box.ParsedTrack, layout *VirtualLayout, kind string) *mp4.StcoBox {
	offs := make([]uint32, len(t.Samples))
	for i := range t.Samples {
		vs := layout.ByTrack(kind, i)
		if vs != nil {
			offs[i] = uint32(vs.VirtOffset)
		}
	}
	return &mp4.StcoBox{ChunkOffset: offs}
}

// buildCtts 仅当存在非零合成偏移时输出；每样本一条目 count=1。
func buildCtts(t *mp4box.ParsedTrack) *mp4.CttsBox {
	has := false
	for _, s := range t.Samples {
		if s.CtsOffset != 0 {
			has = true
			break
		}
	}
	if !has {
		return nil
	}
	n := len(t.Samples)
	counts := make([]uint32, n)
	offsets := make([]int32, n)
	for i, s := range t.Samples {
		counts[i] = 1
		offsets[i] = s.CtsOffset
	}
	b := &mp4.CttsBox{}
	_ = b.AddSampleCountsAndOffset(counts, offsets)
	return b
}

// buildStss 仅输出关键帧（同步样本），sample_number 为 1-based 轨内下标。
func buildStss(t *mp4box.ParsedTrack) *mp4.StssBox {
	var sync []uint32
	for i, s := range t.Samples {
		if s.IsSync {
			sync = append(sync, uint32(i+1))
		}
	}
	if len(sync) == 0 {
		return nil
	}
	return &mp4.StssBox{SampleNumber: sync}
}

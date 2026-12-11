package vmp4

import (
	"bytes"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// 阶段 2：明文渐进 MP4 的 moov 生成器。
//
// 与 fMP4 init 段不同，渐进 moov 携带真实完整样本表：
// stts / stsc / stsz / stco（以及按需 ctts / stss），sample entry 已是剥离 sinf 的
// 明文描述，不含 mvex/trex。stco 偏移取布局回填后的虚拟文件绝对偏移。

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
	var children [][]byte
	if len(m.MvhdBox) > 0 {
		children = append(children, m.MvhdBox)
	}
	if m.VideoTrack != nil {
		children = append(children, buildProgressiveTrak(m.VideoTrack, layout, "video"))
	}
	if m.AudioTrack != nil {
		children = append(children, buildProgressiveTrak(m.AudioTrack, layout, "audio"))
	}
	var moov bytes.Buffer
	mp4box.WriteBox(&moov, "moov", children...)
	return moov.Bytes()
}

func buildProgressiveTrak(t *mp4box.ParsedTrack, layout *VirtualLayout, kind string) []byte {
	stblChildren := [][]byte{
		t.CleanStsdBox,
		buildStts(t),
		buildStsc(),
		buildStsz(t),
		buildStco(t, layout, kind),
	}
	if ctts := buildCtts(t); ctts != nil {
		stblChildren = append(stblChildren, ctts)
	}
	if stss := buildStss(t); stss != nil {
		stblChildren = append(stblChildren, stss)
	}
	var stbl bytes.Buffer
	mp4box.WriteBox(&stbl, "stbl", stblChildren...)

	// dinf + 自引用 dref（与 fMP4 init 段一致）。
	var urlBox bytes.Buffer
	mp4box.WriteFullBox(&urlBox, "url ", 0, 1)
	drefCnt := make([]byte, 4)
	mp4box.PutU32(drefCnt, 0, 1)
	var dref bytes.Buffer
	mp4box.WriteFullBox(&dref, "dref", 0, 0, drefCnt, urlBox.Bytes())
	var dinf bytes.Buffer
	mp4box.WriteBox(&dinf, "dinf", dref.Bytes())

	var minf bytes.Buffer
	mp4box.WriteBox(&minf, "minf", t.MediaHeaderBox, dinf.Bytes(), stbl.Bytes())
	var mdia bytes.Buffer
	mp4box.WriteBox(&mdia, "mdia", t.MdhdBox, t.HdlrBox, minf.Bytes())
	var trak bytes.Buffer
	mp4box.WriteBox(&trak, "trak", t.TkhdBox, mdia.Bytes())
	return trak.Bytes()
}

// buildStts 每样本一条目，sample_count=1，delta=样本时长。
func buildStts(t *mp4box.ParsedTrack) []byte {
	n := len(t.Samples)
	body := make([]byte, 4+8*n)
	mp4box.PutU32(body, 0, uint32(n))
	for i, s := range t.Samples {
		mp4box.PutU32(body, 4+i*8, 1)
		mp4box.PutU32(body, 4+i*8+4, s.Duration)
	}
	var b bytes.Buffer
	mp4box.WriteFullBox(&b, "stts", 0, 0, body)
	return b.Bytes()
}

// buildStsc 每样本归属一个 chunk：单条目 first_chunk=1、samples_per_chunk=1。
func buildStsc() []byte {
	body := make([]byte, 4+12)
	mp4box.PutU32(body, 0, 1)
	mp4box.PutU32(body, 4, 1)  // first_chunk
	mp4box.PutU32(body, 8, 1)  // samples_per_chunk
	mp4box.PutU32(body, 12, 1) // sample_description_index
	var b bytes.Buffer
	mp4box.WriteFullBox(&b, "stsc", 0, 0, body)
	return b.Bytes()
}

// buildStsz 每样本大小（sample_size=0 表示变长）。
func buildStsz(t *mp4box.ParsedTrack) []byte {
	n := len(t.Samples)
	body := make([]byte, 8+4*n)
	mp4box.PutU32(body, 0, 0) // sample_size=0：逐样本给出大小
	mp4box.PutU32(body, 4, uint32(n))
	for i, s := range t.Samples {
		mp4box.PutU32(body, 8+i*4, s.Size)
	}
	var b bytes.Buffer
	mp4box.WriteFullBox(&b, "stsz", 0, 0, body)
	return b.Bytes()
}

// buildStco 每样本一个 chunk，偏移取布局回填后的虚拟文件绝对偏移。
// 当前产物远小于 4GB，使用 32 位 stco；若将来超 4GB 需改 co64。
func buildStco(t *mp4box.ParsedTrack, layout *VirtualLayout, kind string) []byte {
	n := len(t.Samples)
	body := make([]byte, 4+4*n)
	mp4box.PutU32(body, 0, uint32(n))
	for i := range t.Samples {
		vs := layout.ByTrack(kind, i)
		off := uint64(0)
		if vs != nil {
			off = vs.VirtOffset
		}
		mp4box.PutU32(body, 4+i*4, uint32(off))
	}
	var b bytes.Buffer
	mp4box.WriteFullBox(&b, "stco", 0, 0, body)
	return b.Bytes()
}

// buildCtts 仅当存在非零合成偏移时输出。
func buildCtts(t *mp4box.ParsedTrack) []byte {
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
	body := make([]byte, 4+8*n)
	mp4box.PutU32(body, 0, uint32(n))
	for i, s := range t.Samples {
		mp4box.PutU32(body, 4+i*8, 1)
		mp4box.PutI32(body, 4+i*8+4, s.CtsOffset)
	}
	var b bytes.Buffer
	mp4box.WriteFullBox(&b, "ctts", 0, 0, body)
	return b.Bytes()
}

// buildStss 仅输出关键帧（同步样本），sample_number 为 1-based 轨内下标。
func buildStss(t *mp4box.ParsedTrack) []byte {
	var sync []int
	for i, s := range t.Samples {
		if s.IsSync {
			sync = append(sync, i+1)
		}
	}
	if len(sync) == 0 {
		return nil
	}
	body := make([]byte, 4+4*len(sync))
	mp4box.PutU32(body, 0, uint32(len(sync)))
	for i, n := range sync {
		mp4box.PutU32(body, 4+i*4, uint32(n))
	}
	var b bytes.Buffer
	mp4box.WriteFullBox(&b, "stss", 0, 0, body)
	return b.Bytes()
}

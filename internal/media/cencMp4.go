package media

// 明文 MP4 样本表解析 + 双轨 fMP4 组包，命名对齐上游 frontend/src/media/cencMp4.ts。
//
// 样本表解析复用成熟库 github.com/Eyevinn/mp4ff：输入是后端 ffmpeg -c copy
// +faststart 产出的**明文渐进式 MP4**（moov 内含完整 stbl 样本表，sample entry
// 已是 hvc1/avc1/mp4a，无 sinf）；解密由 ffmpeg 完成，本模块不碰 CENC/AES。
// 输出供 MSE：每轨一个 init 段（ftyp+moov），每个 GOP 段一个 moof+mdat，
// 视频 / 音频按视频关键帧边界对齐。fMP4 init/media 组包仍为本模块手写（已验证）。
//
// 与上游 TS 的链路差异：上游直连浏览器需在本地做 CENC-AES-CTR 解密，因此保留
// mimeCodec/encrypted/ivSize/iv/subsamples、sinf 剥离与 senc 解析；本模块处于后端
// 明文链路（ffmpeg 已解密），这些字段不再需要，故省略。

import (
	"bytes"
	"encoding/binary"
	"errors"

	"github.com/Eyevinn/mp4ff/mp4"
)

// SubsampleRange 描述一个样本内一段 clear / encrypted 字节（对齐前端 SubsampleRange）。
type SubsampleRange struct {
	Clear     uint16
	Encrypted uint32
}

// Mp4Sample 描述一个样本（对齐上游 Mp4Sample）。
type Mp4Sample struct {
	Index      int
	Offset     uint64 // 文件内绝对字节偏移
	Size       uint32
	Dts        uint64
	CtsOffset  int32
	Duration   uint32
	IsSync     bool
	IV         []byte               // 每样本 IV（CENC），未保护时为 nil
	Subsamples []SubsampleRange    // subsample 加密分段；nil 表示整样本按流加密
}

// ParsedTrack 解析出的一条轨（视频或音频，对齐上游 ParsedTrack）。
type ParsedTrack struct {
	ID        uint32
	Type      string // "video" | "audio"
	Timescale uint32
	Duration  uint64

	Encrypted bool   // 该轨是否为 CENC 加密
	IVSize    byte   // tenc 默认每样本 IV 长度（8 或 16）

	TkhdBox        []byte // 原始盒字节（组 init 时复用，duration 清零）
	MdhdBox        []byte
	HdlrBox        []byte
	MediaHeaderBox []byte // vmhd / smhd
	CleanStsdBox   []byte // 已剥离 sinf 的明文 stsd 整盒
	Samples        []Mp4Sample
}

// GopSegment 一个 GOP 段：视频样本区间 + 按时间对齐的音频样本区间（对齐上游 GopSegment）。
type GopSegment struct {
	Index      int
	StartSec   float64
	EndSec     float64
	VideoStart int
	VideoEnd   int // exclusive
	AudioStart int
	AudioEnd   int // exclusive
	MinByte    uint64
	MaxByte    uint64 // inclusive
}

// ParsedMp4 解析结果（对齐上游 ParsedMp4）。
type ParsedMp4 struct {
	DurationSec    float64
	MvhdTimescale  uint32
	MvhdBox       []byte // 原始 mvhd 盒字节（渐进 moov 复用，保留真实 timescale/duration）
	VideoTrack     *ParsedTrack
	AudioTrack     *ParsedTrack
	Segments       []GopSegment
}

// --- moov / 样本表解析（mp4ff） -------------------------------------------

// ParseMoov 解析整份明文 MP4；buf 为完整文件字节。
// 上游 parseMoov 需传入 moovStart/moovSize（从 prefix 定位 moov）；后端持有整文件，
// 直接交给 mp4ff 解码 moov，签名相应简化。
func ParseMoov(buf []byte) (*ParsedMp4, error) {
	f, err := mp4.DecodeFile(bytes.NewReader(buf), mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		return nil, err
	}
	if f.Moov == nil {
		return nil, errors.New("moov box not found")
	}

	out := &ParsedMp4{}
	if f.Moov.Mvhd != nil {
		out.MvhdTimescale = f.Moov.Mvhd.Timescale
		if out.MvhdTimescale > 0 {
			out.DurationSec = float64(f.Moov.Mvhd.Duration) / float64(out.MvhdTimescale)
		}
		if mb, err := boxBytes(f.Moov.Mvhd); err == nil {
			out.MvhdBox = mb
		}
	}

	for _, t := range f.Moov.Traks {
		track, err := parseTrack(t)
		if err != nil || track == nil {
			continue
		}
		if track.Type == "video" && out.VideoTrack == nil {
			out.VideoTrack = track
		} else if track.Type == "audio" && out.AudioTrack == nil {
			out.AudioTrack = track
		}
	}

	if out.VideoTrack == nil || len(out.VideoTrack.Samples) == 0 {
		return nil, errors.New("no video track parsed")
	}
	if out.VideoTrack.Timescale > 0 {
		if d := float64(out.VideoTrack.Duration) / float64(out.VideoTrack.Timescale); d > out.DurationSec {
			out.DurationSec = d
		}
	}
	out.Segments = buildGopSegments(out.VideoTrack, out.AudioTrack)
	return out, nil
}

// parseTrack 把 mp4ff 的 TrakBox 转成内部 ParsedTrack；非 vide/soun 轨返回 nil。
func parseTrack(t *mp4.TrakBox) (*ParsedTrack, error) {
	if t.Tkhd == nil || t.Mdia == nil || t.Mdia.Hdlr == nil || t.Mdia.Mdhd == nil || t.Mdia.Minf == nil {
		return nil, errors.New("tkhd/mdia/hdlr/mdhd/minf missing")
	}

	kind := ""
	switch t.Mdia.Hdlr.HandlerType {
	case "vide":
		kind = "video"
	case "soun":
		kind = "audio"
	default:
		return nil, nil
	}

	stbl := t.Mdia.Minf.Stbl
	if stbl == nil || stbl.Stsz == nil {
		return nil, errors.New("stbl/stsz missing")
	}
	nr := stbl.Stsz.GetNrSamples()
	if nr == 0 {
		return nil, errors.New("no samples in track")
	}

	samples, err := t.GetSampleData(1, nr)
	if err != nil {
		return nil, err
	}
	sizes := make([]uint32, nr)
	for i, s := range samples {
		sizes[i] = s.Size
	}
	offsets, err := sampleOffsets(stbl, sizes)
	if err != nil {
		return nil, err
	}
	// 上游 TS 行为：缺 stss 时把所有样本视为同步样本（syncSet.fill(1)）。
	// mp4ff 在无 stss 时默认非 sync，这里显式对齐。
	noStss := stbl.Stss == nil

	// --- 加密元数据：识别 encv/enca，剥离 sinf，取 tenc 默认 IV 长度 ---
	encrypted := false
	ivSize := byte(8)
	var cleanedEntry mp4.Box

	if stbl.Stsd != nil && len(stbl.Stsd.Children) > 0 {
		switch e := stbl.Stsd.Children[0].(type) {
		case *mp4.VisualSampleEntryBox:
			if e.Type() == "encv" {
				encrypted = true
				if e.Sinf != nil && e.Sinf.Schi != nil && e.Sinf.Schi.Tenc != nil {
					if v := e.Sinf.Schi.Tenc.DefaultPerSampleIVSize; v != 0 {
						ivSize = v
					}
				}
				_, _ = e.RemoveEncryption() // 剔 sinf，fourcc 改回 frma 原始格式
			}
			cleanedEntry = e
		case *mp4.AudioSampleEntryBox:
			if e.Type() == "enca" {
				encrypted = true
				if e.Sinf != nil && e.Sinf.Schi != nil && e.Sinf.Schi.Tenc != nil {
					if v := e.Sinf.Schi.Tenc.DefaultPerSampleIVSize; v != 0 {
						ivSize = v
					}
				}
				_, _ = e.RemoveEncryption()
			}
			cleanedEntry = e
		}
	}

	// stbl 内的 senc 盒：mp4ff 先只读不解析，需用 tenc IV 长度二次解析出 IV/subsamples。
	var senc *mp4.SencBox
	for _, c := range stbl.Children {
		if c.Type() == "senc" {
			if sb, ok := c.(*mp4.SencBox); ok {
				senc = sb
				break
			}
		}
	}
	if encrypted && senc != nil {
		_ = senc.ParseReadBox(ivSize, stbl.Saiz)
	}

	ms := make([]Mp4Sample, nr)
	var dts uint64
	for i, s := range samples {
		ms[i] = Mp4Sample{
			Index:     i,
			Offset:    offsets[i],
			Size:      s.Size,
			Dts:       dts,
			CtsOffset: s.CompositionTimeOffset,
			Duration:  s.Dur,
			IsSync:    noStss || s.IsSync(),
		}
		if encrypted && senc != nil {
			if i < len(senc.IVs) {
				ms[i].IV = append([]byte(nil), senc.IVs[i]...)
			}
			if i < len(senc.SubSamples) {
				for _, sp := range senc.SubSamples[i] {
					ms[i].Subsamples = append(ms[i].Subsamples, SubsampleRange{
						Clear:     sp.BytesOfClearData,
						Encrypted: sp.BytesOfProtectedData,
					})
				}
			}
		}
		dts += uint64(s.Dur)
	}

	var mediaHdr mp4.Box
	if kind == "video" {
		mediaHdr = t.Mdia.Minf.Vmhd
	} else {
		mediaHdr = t.Mdia.Minf.Smhd
	}

	tkhdBox, _ := boxBytes(t.Tkhd)
	mdhdBox, _ := boxBytes(t.Mdia.Mdhd)
	hdlrBox, _ := boxBytes(t.Mdia.Hdlr)
	mediaHeaderBox, _ := boxBytes(mediaHdr)
	cleanStsdBox, _ := boxBytes(stbl.Stsd)
	// 加密轨：用剥离 sinf 后的明文 sample entry 重新包 stsd 整盒。
	if cleanedEntry != nil {
		wrapped := &mp4.StsdBox{Version: 0, Flags: 0, SampleCount: 1, Children: []mp4.Box{cleanedEntry}}
		if b, err := boxBytes(wrapped); err == nil {
			cleanStsdBox = b
		}
	}

	return &ParsedTrack{
		ID:             t.Tkhd.TrackID,
		Type:           kind,
		Timescale:      t.Mdia.Mdhd.Timescale,
		Duration:       t.Mdia.Mdhd.Duration,
		Encrypted:      encrypted,
		IVSize:         ivSize,
		TkhdBox:        tkhdBox,
		MdhdBox:        mdhdBox,
		HdlrBox:        hdlrBox,
		MediaHeaderBox: mediaHeaderBox,
		CleanStsdBox:  cleanStsdBox,
		Samples:       ms,
	}, nil
}

// sampleOffsets 依据 stsc + stco/co64 + stsz 累加出每个样本在文件内的绝对偏移。
func sampleOffsets(stbl *mp4.StblBox, sizes []uint32) ([]uint64, error) {
	var chunkOff []uint64
	switch {
	case stbl.Stco != nil:
		for _, c := range stbl.Stco.ChunkOffset {
			chunkOff = append(chunkOff, uint64(c))
		}
	case stbl.Co64 != nil:
		chunkOff = append(chunkOff, stbl.Co64.ChunkOffset...)
	default:
		return nil, errors.New("no stco/co64 box")
	}
	if stbl.Stsc == nil {
		return nil, errors.New("no stsc box")
	}

	offsets := make([]uint64, len(sizes))
	cursor := 0
	entries := stbl.Stsc.Entries
	for ei, e := range entries {
		nextFirstChunk := uint32(len(chunkOff) + 1)
		if ei+1 < len(entries) {
			nextFirstChunk = entries[ei+1].FirstChunk
		}
		for ch := e.FirstChunk; ch < nextFirstChunk && int(ch-1) < len(chunkOff); ch++ {
			off := chunkOff[ch-1]
			for k := uint32(0); k < e.SamplesPerChunk && cursor < len(sizes); k++ {
				offsets[cursor] = off
				off += uint64(sizes[cursor])
				cursor++
			}
		}
	}
	return offsets, nil
}

// locateMoov 在 prefix 字节里按顶层盒顺序定位 moov，返回其起始偏移与尺寸（对齐前端 locateMoovBox）。
func locateMoov(buf []byte) (start, size uint64, ok bool) {
	pos := 0
	for pos+8 <= len(buf) {
		sz := binary.BigEndian.Uint32(buf[pos:])
		typ := string(buf[pos+4 : pos+8])
		hdr := 8
		if sz == 1 { // 64-bit 盒
			if pos+16 > len(buf) {
				return 0, 0, false
			}
			sz = uint32(binary.BigEndian.Uint64(buf[pos+8:]))
			hdr = 16
		}
		if int(sz) < hdr {
			return 0, 0, false
		}
		if typ == "moov" {
			return uint64(pos), uint64(sz), true
		}
		pos += int(sz)
	}
	return 0, 0, false
}

// boxBytes 把库盒序列化回完整字节，供 init 段原样复用。
func boxBytes(b mp4.Box) ([]byte, error) {
	if b == nil {
		return nil, nil
	}
	var buf bytes.Buffer
	if err := b.Encode(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// buildGopSegments 按视频关键帧分组到约 2.5s 一段，并把音频样本游标推到段末对齐。
func buildGopSegments(video, audio *ParsedTrack) []GopSegment {
	if video == nil || len(video.Samples) == 0 {
		return nil
	}
	keyIndices := []int{}
	for i, s := range video.Samples {
		if s.IsSync || i == 0 {
			keyIndices = append(keyIndices, i)
		}
	}

	const targetDurSec = 2.5
	var segs []GopSegment
	k := 0
	audioCursor := 0
	aSamples := []Mp4Sample{}
	aScale := uint32(1)
	if audio != nil {
		aSamples = audio.Samples
		aScale = audio.Timescale
	}

	for k < len(keyIndices) {
		vStart := keyIndices[k]
		startSec := float64(video.Samples[vStart].Dts) / float64(video.Timescale)
		nextK := k + 1
		for nextK < len(keyIndices) {
			candSec := float64(video.Samples[keyIndices[nextK]].Dts) / float64(video.Timescale)
			if candSec-startSec >= targetDurSec {
				break
			}
			nextK++
		}
		vEnd := len(video.Samples)
		if nextK < len(keyIndices) {
			vEnd = keyIndices[nextK]
		}
		lastV := video.Samples[vEnd-1]
		endSec := float64(lastV.Dts+uint64(lastV.Duration)) / float64(video.Timescale)

		aStart := audioCursor
		if nextK >= len(keyIndices) {
			audioCursor = len(aSamples)
		} else {
			for audioCursor < len(aSamples) && float64(aSamples[audioCursor].Dts)/float64(aScale) < endSec {
				audioCursor++
			}
		}
		aEnd := audioCursor

		// 段内字节区间（对齐上游 minByte/maxByte，maxByte inclusive）。
		var minByte, maxByte uint64
		hasRange := false
		addToRange := func(s *Mp4Sample) {
			if !hasRange || s.Offset < minByte {
				minByte = s.Offset
			}
			if end := s.Offset + uint64(s.Size) - 1; end > maxByte {
				maxByte = end
			}
			hasRange = true
		}
		for i := vStart; i < vEnd; i++ {
			addToRange(&video.Samples[i])
		}
		for i := aStart; i < aEnd; i++ {
			addToRange(&aSamples[i])
		}
		if !hasRange {
			minByte, maxByte = 0, 0
		}

		segs = append(segs, GopSegment{
			Index:      len(segs),
			StartSec:   startSec,
			EndSec:     endSec,
			VideoStart: vStart,
			VideoEnd:   vEnd,
			AudioStart: aStart,
			AudioEnd:   aEnd,
			MinByte:    minByte,
			MaxByte:    maxByte,
		})
		k = nextK
	}
	return segs
}

// --- fMP4 组包 -------------------------------------------------------------

func mp4WriteBox(b *bytes.Buffer, typ string, children ...[]byte) {
	var bodyLen int
	for _, c := range children {
		bodyLen += len(c)
	}
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], uint32(8+bodyLen))
	copy(hdr[4:8], typ)
	b.Write(hdr[:])
	for _, c := range children {
		b.Write(c)
	}
}

func mp4WriteFullBox(b *bytes.Buffer, typ string, ver byte, flags uint32, children ...[]byte) {
	var vf [4]byte
	vf[0] = ver
	vf[1] = byte(flags >> 16)
	vf[2] = byte(flags >> 8)
	vf[3] = byte(flags)
	mp4WriteBox(b, typ, append([][]byte{vf[:]}, children...)...)
}

func mp4PutU32(buf []byte, off int, v uint32) { binary.BigEndian.PutUint32(buf[off:], v) }
func mp4PutI32(buf []byte, off int, v int32)  { binary.BigEndian.PutUint32(buf[off:], uint32(v)) }
func mp4PutU64(buf []byte, off int, v uint64) { binary.BigEndian.PutUint64(buf[off:], v) }

// BuildInitSegment 生成该轨的 fMP4 初始化段（ftyp+moov）。
func (t *ParsedTrack) BuildInitSegment() []byte {
	ftypPayload := []byte{
		0x69, 0x73, 0x6f, 0x35, // iso5
		0x00, 0x00, 0x00, 0x01, // minor version
		0x69, 0x73, 0x6f, 0x6d, // isom
		0x69, 0x73, 0x6f, 0x35, // iso5
		0x64, 0x61, 0x73, 0x68, // dash
		0x6d, 0x70, 0x34, 0x31, // mp41
	}
	var ftyp bytes.Buffer
	mp4WriteBox(&ftyp, "ftyp", ftypPayload)

	// mvhd v0，duration=0（MSE 用 MediaSource.duration + 分片时长）
	mvhdBody := make([]byte, 96)
	mp4PutU32(mvhdBody, 8, t.Timescale)
	mp4PutU32(mvhdBody, 12, 0)
	mp4PutU32(mvhdBody, 16, 0x00010000) // rate 1.0
	mvhdBody[20] = 0x01                  // volume 1.0
	mp4PutU32(mvhdBody, 32, 0x00010000)
	mp4PutU32(mvhdBody, 48, 0x00010000)
	mp4PutU32(mvhdBody, 64, 0x40000000)
	mp4PutU32(mvhdBody, 92, t.ID+1) // next_track_ID
	var mvhd bytes.Buffer
	mp4WriteFullBox(&mvhd, "mvhd", 0, 0, mvhdBody)

	// tkhd / mdhd duration 清零
	tkhd := append([]byte(nil), t.TkhdBox...)
	if tkhd[8] == 0 {
		mp4PutU32(tkhd, 8+20, 0)
	} else {
		mp4PutU64(tkhd, 8+28, 0)
	}
	mdhd := append([]byte(nil), t.MdhdBox...)
	if mdhd[8] == 0 {
		mp4PutU32(mdhd, 8+16, 0)
	} else {
		mp4PutU64(mdhd, 8+24, 0)
	}

	// dinf + 空 dref
	var urlBox bytes.Buffer
	mp4WriteFullBox(&urlBox, "url ", 0, 1)
	drefCnt := make([]byte, 4)
	mp4PutU32(drefCnt, 0, 1)
	var dref bytes.Buffer
	mp4WriteFullBox(&dref, "dref", 0, 0, drefCnt, urlBox.Bytes())
	var dinf bytes.Buffer
	mp4WriteBox(&dinf, "dinf", dref.Bytes())

	zero4 := make([]byte, 4)
	zero8 := make([]byte, 8)
	var stts, stsc, stsz, stco bytes.Buffer
	mp4WriteFullBox(&stts, "stts", 0, 0, zero4)
	mp4WriteFullBox(&stsc, "stsc", 0, 0, zero4)
	mp4WriteFullBox(&stsz, "stsz", 0, 0, zero8)
	mp4WriteFullBox(&stco, "stco", 0, 0, zero4)
	var stbl bytes.Buffer
	mp4WriteBox(&stbl, "stbl", t.CleanStsdBox, stts.Bytes(), stsc.Bytes(), stsz.Bytes(), stco.Bytes())

	var minf bytes.Buffer
	mp4WriteBox(&minf, "minf", t.MediaHeaderBox, dinf.Bytes(), stbl.Bytes())
	var mdia bytes.Buffer
	mp4WriteBox(&mdia, "mdia", mdhd, t.HdlrBox, minf.Bytes())
	var trak bytes.Buffer
	mp4WriteBox(&trak, "trak", tkhd, mdia.Bytes())

	// mvex -> trex
	trexBody := make([]byte, 20)
	mp4PutU32(trexBody, 0, t.ID)
	mp4PutU32(trexBody, 4, 1) // default_sample_description_index
	var trex bytes.Buffer
	mp4WriteFullBox(&trex, "trex", 0, 0, trexBody)
	var mvex bytes.Buffer
	mp4WriteBox(&mvex, "mvex", trex.Bytes())

	var moov bytes.Buffer
	mp4WriteBox(&moov, "moov", mvhd.Bytes(), trak.Bytes(), mvex.Bytes())

	var out bytes.Buffer
	out.Write(ftyp.Bytes())
	out.Write(moov.Bytes())
	return out.Bytes()
}

// BuildMediaSegment 生成一轨一个 moof+mdat；payloads 与 samples 一一对应。
func BuildMediaSegment(trackID, seqNum uint32, samples []Mp4Sample, payloads [][]byte) []byte {
	count := len(samples)
	var baseDts uint64
	if count > 0 {
		baseDts = samples[0].Dts
	}

	mfhdBody := make([]byte, 4)
	mp4PutU32(mfhdBody, 0, seqNum)
	var mfhd bytes.Buffer
	mp4WriteFullBox(&mfhd, "mfhd", 0, 0, mfhdBody)

	tfhdBody := make([]byte, 4)
	mp4PutU32(tfhdBody, 0, trackID)
	var tfhd bytes.Buffer
	mp4WriteFullBox(&tfhd, "tfhd", 0, 0x020000, tfhdBody) // default-base-is-moof

	tfdtBody := make([]byte, 8)
	mp4PutU64(tfdtBody, 0, baseDts)
	var tfdt bytes.Buffer
	mp4WriteFullBox(&tfdt, "tfdt", 1, 0, tfdtBody)

	// trun v1: data_offset + duration + size + flags + cts_offset
	trunBody := make([]byte, 8+count*16)
	mp4PutU32(trunBody, 0, uint32(count))
	for i, s := range samples {
		off := 8 + i*16
		mp4PutU32(trunBody, off, s.Duration)
		mp4PutU32(trunBody, off+4, uint32(len(payloads[i])))
		flags := uint32(0x01010000)
		if s.IsSync {
			flags = 0x02000000
		}
		mp4PutU32(trunBody, off+8, flags)
		mp4PutI32(trunBody, off+12, s.CtsOffset)
	}
	var trun bytes.Buffer
	mp4WriteFullBox(&trun, "trun", 1, 0x000f01, trunBody)

	var traf bytes.Buffer
	mp4WriteBox(&traf, "traf", tfhd.Bytes(), tfdt.Bytes(), trun.Bytes())
	var moof bytes.Buffer
	mp4WriteBox(&moof, "moof", mfhd.Bytes(), traf.Bytes())

	// 回填 trun data_offset：指向紧随 moof 的 mdat payload 起点。
	// 盒内偏移 = 盒头 8 + full box version/flags 4 + trunBody 内 data_offset 字段 4。
	moofLen := moof.Len()
	dataOffset := moofLen + 8
	trunStartInMoof := moofLen - trun.Len()
	mp4PutU32(moof.Bytes()[trunStartInMoof:], 16, uint32(dataOffset))

	var mdat bytes.Buffer
	var payloadLen int
	for _, p := range payloads {
		payloadLen += len(p)
	}
	mdatHdr := make([]byte, 8)
	mp4PutU32(mdatHdr, 0, uint32(8+payloadLen))
	copy(mdatHdr[4:8], "mdat")
	mdat.Write(mdatHdr)
	for _, p := range payloads {
		mdat.Write(p)
	}

	var out bytes.Buffer
	out.Write(moof.Bytes())
	out.Write(mdat.Bytes())
	return out.Bytes()
}

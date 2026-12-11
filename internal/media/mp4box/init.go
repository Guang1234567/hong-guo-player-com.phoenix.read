package mp4box

import "bytes"

// BuildInitSegment 生成一条轨的 fMP4 init 段（ftyp + moov，含 mvex/trex）。
// mvhd/tkhd/mdhd 的 duration 清零，时长由 MSE 的 MediaSource 与分片时长提供。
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
	WriteBox(&ftyp, "ftyp", ftypPayload)

	// mvhd v0，duration=0（MSE 用 MediaSource.duration + 分片时长）
	mvhdBody := make([]byte, 96)
	PutU32(mvhdBody, 8, t.Timescale)
	PutU32(mvhdBody, 12, 0)
	PutU32(mvhdBody, 16, 0x00010000) // rate 1.0
	mvhdBody[20] = 0x01              // volume 1.0
	PutU32(mvhdBody, 32, 0x00010000)
	PutU32(mvhdBody, 48, 0x00010000)
	PutU32(mvhdBody, 64, 0x40000000)
	PutU32(mvhdBody, 92, t.ID+1) // next_track_ID
	var mvhd bytes.Buffer
	WriteFullBox(&mvhd, "mvhd", 0, 0, mvhdBody)

	// tkhd / mdhd duration 清零
	tkhd := append([]byte(nil), t.TkhdBox...)
	if tkhd[8] == 0 {
		PutU32(tkhd, 8+20, 0)
	} else {
		PutU64(tkhd, 8+28, 0)
	}
	mdhd := append([]byte(nil), t.MdhdBox...)
	if mdhd[8] == 0 {
		PutU32(mdhd, 8+16, 0)
	} else {
		PutU64(mdhd, 8+24, 0)
	}

	// dinf + 空 dref
	var urlBox bytes.Buffer
	WriteFullBox(&urlBox, "url ", 0, 1)
	drefCnt := make([]byte, 4)
	PutU32(drefCnt, 0, 1)
	var dref bytes.Buffer
	WriteFullBox(&dref, "dref", 0, 0, drefCnt, urlBox.Bytes())
	var dinf bytes.Buffer
	WriteBox(&dinf, "dinf", dref.Bytes())

	zero4 := make([]byte, 4)
	zero8 := make([]byte, 8)
	var stts, stsc, stsz, stco bytes.Buffer
	WriteFullBox(&stts, "stts", 0, 0, zero4)
	WriteFullBox(&stsc, "stsc", 0, 0, zero4)
	WriteFullBox(&stsz, "stsz", 0, 0, zero8)
	WriteFullBox(&stco, "stco", 0, 0, zero4)
	var stbl bytes.Buffer
	WriteBox(&stbl, "stbl", t.CleanStsdBox, stts.Bytes(), stsc.Bytes(), stsz.Bytes(), stco.Bytes())

	var minf bytes.Buffer
	WriteBox(&minf, "minf", t.MediaHeaderBox, dinf.Bytes(), stbl.Bytes())
	var mdia bytes.Buffer
	WriteBox(&mdia, "mdia", mdhd, t.HdlrBox, minf.Bytes())
	var trak bytes.Buffer
	WriteBox(&trak, "trak", tkhd, mdia.Bytes())

	// mvex -> trex
	trexBody := make([]byte, 20)
	PutU32(trexBody, 0, t.ID)
	PutU32(trexBody, 4, 1) // default_sample_description_index
	var trex bytes.Buffer
	WriteFullBox(&trex, "trex", 0, 0, trexBody)
	var mvex bytes.Buffer
	WriteBox(&mvex, "mvex", trex.Bytes())

	var moov bytes.Buffer
	WriteBox(&moov, "moov", mvhd.Bytes(), trak.Bytes(), mvex.Bytes())

	var out bytes.Buffer
	out.Write(ftyp.Bytes())
	out.Write(moov.Bytes())
	return out.Bytes()
}

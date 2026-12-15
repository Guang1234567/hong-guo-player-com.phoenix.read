package mp4box

import "bytes"

// BuildMediaSegment 生成一轨一个 moof+mdat；payloads 与 samples 一一对应。
//
// tfdt baseMediaDecodeTime 取 samples[0].Dts：静态样本表的 Dts 从 0 按 Duration 累加，
// 即整集绝对解码刻度，写出的分片自带全局连续轴基准（前端 timestampOffset 置 0）。
// 片内各样本相对偏移、composition offset 由 trun 原样携带，不在此平移。
//
// 本函数位于中立包 mp4box，供 media 明文链路与纯 Go MSE 子包共同复用，避免子包反向
// import media 形成循环依赖。
func BuildMediaSegment(trackID, seqNum uint32, samples []Mp4Sample, payloads [][]byte) []byte {
	count := len(samples)
	var baseDts uint64
	if count > 0 {
		baseDts = samples[0].Dts
	}

	mfhdBody := make([]byte, 4)
	PutU32(mfhdBody, 0, seqNum)
	var mfhd bytes.Buffer
	WriteFullBox(&mfhd, "mfhd", 0, 0, mfhdBody)

	tfhdBody := make([]byte, 4)
	PutU32(tfhdBody, 0, trackID)
	var tfhd bytes.Buffer
	WriteFullBox(&tfhd, "tfhd", 0, 0x020000, tfhdBody) // default-base-is-moof

	tfdtBody := make([]byte, 8)
	PutU64(tfdtBody, 0, baseDts)
	var tfdt bytes.Buffer
	WriteFullBox(&tfdt, "tfdt", 1, 0, tfdtBody)

	// trun v1: data_offset + duration + size + flags + cts_offset
	trunBody := make([]byte, 8+count*16)
	PutU32(trunBody, 0, uint32(count))
	for i, s := range samples {
		off := 8 + i*16
		PutU32(trunBody, off, s.Duration)
		PutU32(trunBody, off+4, uint32(len(payloads[i])))
		flags := uint32(0x01010000)
		if s.IsSync {
			flags = 0x02000000
		}
		PutU32(trunBody, off+8, flags)
		PutI32(trunBody, off+12, s.CtsOffset)
	}
	var trun bytes.Buffer
	WriteFullBox(&trun, "trun", 1, 0x000f01, trunBody)

	var traf bytes.Buffer
	WriteBox(&traf, "traf", tfhd.Bytes(), tfdt.Bytes(), trun.Bytes())
	var moof bytes.Buffer
	WriteBox(&moof, "moof", mfhd.Bytes(), traf.Bytes())

	// 回填 trun data_offset：指向紧随 moof 的 mdat payload 起点。
	// 盒内偏移 = 盒头 8 + full box version/flags 4 + trunBody 内 data_offset 字段 4。
	moofLen := moof.Len()
	dataOffset := moofLen + 8
	trunStartInMoof := moofLen - trun.Len()
	PutU32(moof.Bytes()[trunStartInMoof:], 16, uint32(dataOffset))

	var mdat bytes.Buffer
	var payloadLen int
	for _, p := range payloads {
		payloadLen += len(p)
	}
	mdatHdr := make([]byte, 8)
	PutU32(mdatHdr, 0, uint32(8+payloadLen))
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

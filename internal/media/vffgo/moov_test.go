package vffgo

import (
	"bytes"
	"strings"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

func TestZZProgressiveMoov(t *testing.T) {
	vid := &mp4box.ParsedTrack{
		ID: 1, Type: "video", Timescale: 30000,
		TkhdBox:        dummyBox("tkhd"),
		MdhdBox:        dummyBox("mdhd"),
		HdlrBox:        dummyBox("hdlr"),
		MediaHeaderBox: dummyBox("vmhd"),
		CleanStsdBox:   dummyBox("stsd"),
		Samples: []mp4box.Mp4Sample{
			{Index: 0, Offset: 100, Size: 50, Duration: 33, IsSync: true},
			{Index: 1, Offset: 200, Size: 40, Duration: 33},
			{Index: 2, Offset: 300, Size: 60, Duration: 33},
		},
	}
	aud := &mp4box.ParsedTrack{
		ID: 2, Type: "audio", Timescale: 48000,
		TkhdBox:        dummyBox("tkhd"),
		MdhdBox:        dummyBox("mdhd"),
		HdlrBox:        dummyBox("hdlr"),
		MediaHeaderBox: dummyBox("smhd"),
		CleanStsdBox:   dummyBox("stsd"),
		Samples: []mp4box.Mp4Sample{
			{Index: 0, Offset: 150, Size: 10, Duration: 1024},
			{Index: 1, Offset: 250, Size: 10, Duration: 1024},
		},
	}
	m := &mp4box.ParsedMp4{MvhdTimescale: 30000, VideoTrack: vid, AudioTrack: aud}
	m.MvhdBox = dummyBox("mvhd")

	layout := BuildVirtualLayout(m)
	moov := BuildProgressiveMoov(m, layout)

	// moov 长度已回填布局
	if layout.MoovSize != uint64(len(moov)) {
		t.Fatalf("moovSize=%d len=%d", layout.MoovSize, len(moov))
	}

	s := string(moov)
	// 必备盒
	for _, want := range []string{"moov", "trak", "mdia", "minf", "stbl", "stsd", "stts", "stsc", "stsz", "stco", "dinf", "dref"} {
		if !strings.Contains(s, want) {
			t.Errorf("moov missing box %q", want)
		}
	}
	// 两个 trak
	if strings.Count(s, "trak") < 2 {
		t.Errorf("expect 2 trak, got %d", strings.Count(s, "trak"))
	}
	// 不得残留加密盒 / fMP4 盒
	for _, bad := range []string{"sinf", "senc", "encv", "enca", "mvex", "trex", "moof", "mdat"} {
		if strings.Contains(s, bad) {
			t.Errorf("moov should not contain %q", bad)
		}
	}

	// stco 首条偏移 = 视频首样本 VirtOffset
	v0 := layout.ByTrack("video", 0)
	if v0 == nil {
		t.Fatal("video sample 0 missing")
	}
	if v0.VirtOffset != layout.MdatPayloadBase() {
		t.Errorf("first sample virt offset=%d base=%d", v0.VirtOffset, layout.MdatPayloadBase())
	}

	// 总长 = ftyp + moov + mdat 头 + 样本字节
	if layout.TotalBytes() != ftypBoxSize+layout.MoovSize+mdatHeaderSize+layout.MdatBytes {
		t.Errorf("total bytes wrong: %d", layout.TotalBytes())
	}
}

// dummyBox 造一个指定类型的最小合法盒（8 字节头 + 空 body），供占位复用。
func dummyBox(typ string) []byte {
	var b bytes.Buffer
	mp4box.WriteBox(&b, typ)
	return b.Bytes()
}

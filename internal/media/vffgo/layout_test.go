package vffgo

import (
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

func TestZZVirtualLayout(t *testing.T) {
	video := &mp4box.ParsedTrack{
		ID: 1, Type: "video",
		Samples: []mp4box.Mp4Sample{
			{Index: 0, Offset: 100, Size: 50, Duration: 33, IsSync: true},
			{Index: 1, Offset: 200, Size: 40, Duration: 33},
			{Index: 2, Offset: 300, Size: 60, Duration: 33},
		},
	}
	audio := &mp4box.ParsedTrack{
		ID: 2, Type: "audio",
		Samples: []mp4box.Mp4Sample{
			{Index: 0, Offset: 150, Size: 10, Duration: 1024},
			{Index: 1, Offset: 250, Size: 10, Duration: 1024},
		},
	}
	m := &mp4box.ParsedMp4{VideoTrack: video, AudioTrack: audio}

	l := BuildVirtualLayout(m)

	// 样本数一致
	if l.TrackSampleCount("video") != 3 || l.TrackSampleCount("audio") != 2 {
		t.Fatalf("track counts wrong: v=%d a=%d", l.TrackSampleCount("video"), l.TrackSampleCount("audio"))
	}
	if len(l.Samples) != 5 {
		t.Fatalf("global samples=%d", len(l.Samples))
	}

	// 交错顺序保留：v0 a0 v1 a1 v2
	wantOrder := []string{"video", "audio", "video", "audio", "video"}
	for i, w := range wantOrder {
		if l.Samples[i].Track != w {
			t.Fatalf("order[%d]=%s want %s", i, l.Samples[i].Track, w)
		}
	}

	// RelOffset 累加且无重叠
	var expectRel uint64
	for i := range l.Samples {
		s := &l.Samples[i]
		if s.RelOffset != expectRel {
			t.Fatalf("sample %d rel=%d want %d", i, s.RelOffset, expectRel)
		}
		expectRel += uint64(s.Size)
	}
	if l.MdatBytes != 170 {
		t.Fatalf("mdat bytes=%d want 170", l.MdatBytes)
	}

	// 回填 moov 长度后绝对偏移与总长
	l.SetMoovSize(1000)
	base := l.FtypSize + 1000 + l.MdatHdr
	if l.MdatPayloadBase() != base {
		t.Fatalf("mdat base=%d want %d", l.MdatPayloadBase(), base)
	}
	for i := range l.Samples {
		if l.Samples[i].VirtOffset != base+l.Samples[i].RelOffset {
			t.Fatalf("virt offset wrong at %d", i)
		}
	}
	if l.TotalBytes() != 28+1000+8+170 {
		t.Fatalf("total=%d", l.TotalBytes())
	}

	// ByTrack 回查
	if v1 := l.ByTrack("video", 1); v1 == nil || v1.SrcOffset != 200 {
		t.Fatal("ByTrack video miss")
	}
	if a0 := l.ByTrack("audio", 0); a0 == nil || a0.SrcOffset != 150 {
		t.Fatal("ByTrack audio miss")
	}
	if l.ByTrack("video", 99) != nil {
		t.Fatal("out-of-range should be nil")
	}

	// Range 映射：覆盖 a0(rel50) 与 v1(rel60)
	lo := base + 50
	hi := base + 100
	idx := l.SamplesInRange(lo, hi)
	if len(idx) != 2 {
		t.Fatalf("range samples=%d want 2", len(idx))
	}
	if l.Samples[idx[0]].Track != "audio" || l.Samples[idx[1]].Track != "video" {
		t.Fatalf("range order wrong: %s %s", l.Samples[idx[0]].Track, l.Samples[idx[1]].Track)
	}

	// 区间落在样本内部：首尾样本都应被包含
	mid := base + 65
	idx2 := l.SamplesInRange(mid, mid+1)
	if len(idx2) != 1 || l.Samples[idx2[0]].SampleIdx != 1 {
		t.Fatalf("mid range wrong: %+v", idx2)
	}
}

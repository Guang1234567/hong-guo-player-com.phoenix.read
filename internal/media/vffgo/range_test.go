package vffgo

import (
	"bytes"
	"context"
	"math"
	"net/http/httptest"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

func TestZZParseByteRange(t *testing.T) {
	const total uint64 = 1000
	cases := []struct {
		header string
		valid  bool
		bad    bool
		open   bool
		lo, hi uint64
	}{
		{"", false, false, false, 0, total - 1},          // 全量
		{"bytes=0-", true, false, true, 0, total - 1},    // 开区间
		{"bytes=100-199", true, false, false, 100, 199},  // 闭区间
		{"bytes=500-", true, false, true, 500, 999},      // 开区间到末尾
		{"bytes=-200", true, false, false, 800, 999},     // 后缀
		{"bytes=900-1200", true, false, false, 900, 999}, // 右端越界截断
		{"bytes=1000-", false, true, false, 0, 0},        // 起始越界
		{"bytes=200-100", false, true, false, 0, 0},      // 反向区间
		{"bytes=abc-10", false, true, false, 0, 0},       // 非法数字
		{"items=0-10", false, true, false, 0, 0},         // 非 bytes 单位
	}
	for _, c := range cases {
		r := parseByteRange(c.header, total)
		if r.bad != c.bad {
			t.Errorf("%q: bad=%v want %v", c.header, r.bad, c.bad)
			continue
		}
		if c.bad {
			continue
		}
		if r.valid != c.valid || r.lo != c.lo || r.hi != c.hi {
			t.Errorf("%q: got [%d,%d] valid=%v want [%d,%d] valid=%v", c.header, r.lo, r.hi, r.valid, c.lo, c.hi, c.valid)
		}
		if r.open != c.open {
			t.Errorf("%q: open=%v want %v", c.header, r.open, c.open)
		}
	}
}

func zzBuildTestSession(t *testing.T) (*Manager, *vffgoSession) {
	vid := &mp4box.ParsedTrack{
		ID: 1, Type: "video", Timescale: 30000,
		TkhdBox: dummyBox("tkhd"), MdhdBox: dummyBox("mdhd"), HdlrBox: dummyBox("hdlr"),
		MediaHeaderBox: dummyBox("vmhd"), CleanStsdBox: dummyBox("stsd"),
		Samples: []mp4box.Mp4Sample{
			{Index: 0, Offset: 100, Size: 50, Duration: 33, IsSync: true},
			{Index: 1, Offset: 200, Size: 40, Duration: 33},
			{Index: 2, Offset: 300, Size: 60, Duration: 33},
		},
	}
	aud := &mp4box.ParsedTrack{
		ID: 2, Type: "audio", Timescale: 48000,
		TkhdBox: dummyBox("tkhd"), MdhdBox: dummyBox("mdhd"), HdlrBox: dummyBox("hdlr"),
		MediaHeaderBox: dummyBox("smhd"), CleanStsdBox: dummyBox("stsd"),
		Samples: []mp4box.Mp4Sample{
			{Index: 0, Offset: 150, Size: 10, Duration: 1024},
			{Index: 1, Offset: 250, Size: 10, Duration: 1024},
		},
	}
	m := &mp4box.ParsedMp4{MvhdTimescale: 30000, VideoTrack: vid, AudioTrack: aud}
	m.MvhdBox = dummyBox("mvhd")

	layout := BuildVirtualLayout(m)
	moov := BuildProgressiveMoov(m, layout)
	mgr := NewManager(&fakeBackend{}, t.TempDir(), 1<<20)
	se := &vffgoSession{
		source:  Source{SeriesID: "s", EpisodeID: "e"},
		parsed:  m,
		layout:  layout,
		ftyp:    FtypBox(),
		moov:    moov,
		mdatHdr: MdatHeader(layout.MdatBytes),
	}
	return mgr, se
}

// zzSeedCipherCache 把覆盖全部样本上游区间的连续密文段一次回填，对齐真实整簇回填口径。
func zzSeedCipherCache(mgr *Manager, prefix string, se *vffgoSession) {
	var minOff, maxOff uint64 = math.MaxUint64, 0
	for i := range se.layout.Samples {
		vs := &se.layout.Samples[i]
		if vs.SrcOffset < minOff {
			minOff = vs.SrcOffset
		}
		if end := vs.SrcOffset + uint64(vs.Size); end > maxOff {
			maxOff = end
		}
	}
	raw := make([]byte, maxOff-minOff)
	for i := range se.layout.Samples {
		vs := &se.layout.Samples[i]
		copy(raw[vs.SrcOffset-minOff:], bytes.Repeat([]byte{byte(vs.SampleIdx + 1)}, int(vs.Size)))
	}
	mgr.cache.PutCipher(prefix, int64(minOff), raw)
}

func TestZZVffgoRangeStaticSegments(t *testing.T) {
	mgr, se := zzBuildTestSession(t)
	ctx := context.Background()
	moovEnd := se.MoovEnd()

	// 整段 ftyp。
	body, err := se.readRange(ctx, mgr, 0, uint64(len(se.ftyp))-1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(body, se.ftyp) {
		t.Fatal("ftyp range mismatch")
	}

	// ftyp 局部切片。
	body, _ = se.readRange(ctx, mgr, 5, 10)
	if !bytes.Equal(body, se.ftyp[5:11]) {
		t.Fatal("ftyp partial mismatch")
	}

	// 整段 moov。
	body, _ = se.readRange(ctx, mgr, uint64(len(se.ftyp)), moovEnd-1)
	if !bytes.Equal(body, se.moov) {
		t.Fatal("moov range mismatch")
	}

	// mdat 盒头。
	body, _ = se.readRange(ctx, mgr, moovEnd, moovEnd+7)
	if !bytes.Equal(body, se.mdatHdr) {
		t.Fatal("mdat header mismatch")
	}

	// 越界起始 → 416。
	if _, err := se.readRange(ctx, mgr, se.TotalBytes(), se.TotalBytes()); err != ErrRangeUnsatisfiable {
		t.Fatalf("want unsatisfiable, got %v", err)
	}
}

func TestZZVffgoRangePayload(t *testing.T) {
	mgr, se := zzBuildTestSession(t)
	ctx := context.Background()
	src := se.source
	prefix := flowPrefix(src)

	// 预置每个样本密文到内存缓存，避免回源；密文按样本可识别填充（fake dec 为 nil，原样返回）。
	zzSeedCipherCache(mgr, prefix, se)

	payBase := se.PayloadBase()
	// 取 payload 前 30 字节，应落在前 1~2 个样本内。
	wantLen := uint64(30)
	body, err := se.readRange(ctx, mgr, payBase, payBase+wantLen-1)
	if err != nil {
		t.Fatal(err)
	}
	if uint64(len(body)) != wantLen {
		t.Fatalf("payload len=%d want %d", len(body), wantLen)
	}

	// 逐样本核对裁剪内容与预置明文一致。
	for i := range se.layout.Samples {
		vs := &se.layout.Samples[i]
		if vs.VirtOffset >= payBase+wantLen {
			break
		}
		sLo := max(payBase, vs.VirtOffset)
		sHi := min(payBase+wantLen-1, vs.VirtOffset+uint64(vs.Size)-1)
		if sLo > sHi {
			continue
		}
		off := sLo - payBase
		seg := body[off : off+(sHi-sLo+1)]
		want := bytes.Repeat([]byte{byte(vs.SampleIdx + 1)}, int(sHi-sLo+1))
		if !bytes.Equal(seg, want) {
			t.Fatalf("sample %d payload segment mismatch", i)
		}
	}
}

// streamRange 与 readRange 对同一区间回吐的明文字节必须一致（开放区间只改分批 flush，不改裁剪规则）。
func TestZZVffgoStreamRangeMatchesRead(t *testing.T) {
	mgr, se := zzBuildTestSession(t)
	ctx := context.Background()
	src := se.source
	prefix := flowPrefix(src)
	zzSeedCipherCache(mgr, prefix, se)

	total := se.TotalBytes()
	body, err := se.readRange(ctx, mgr, 0, total-1)
	if err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	if err := se.streamRange(ctx, rec, mgr, 0, total-1); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rec.Body.Bytes(), body) {
		t.Fatalf("streamRange body len=%d, readRange len=%d, mismatch", rec.Body.Len(), len(body))
	}

	// 中段开放起点裁剪。
	lo := uint64(se.PayloadBase() + 12)
	bodyMid, err := se.readRange(ctx, mgr, lo, total-1)
	if err != nil {
		t.Fatal(err)
	}
	recMid := httptest.NewRecorder()
	if err := se.streamRange(ctx, recMid, mgr, lo, total-1); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(recMid.Body.Bytes(), bodyMid) {
		t.Fatalf("mid streamRange mismatch: got %d want %d", recMid.Body.Len(), len(bodyMid))
	}
}

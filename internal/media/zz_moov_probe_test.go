package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vmp4"
)

// 阶段 0 探针：统计双轨样本数、mdat 物理排列（分轨/交错）、样本字节布局。
// 运行：$env:PROBE_URL="..."; $env:PROBE_KEY="..."; go test ./internal/media/ -run TestZZMoovProbe -v
func TestZZMoovProbe(t *testing.T) {
	url := os.Getenv("PROBE_URL")
	if url == "" {
		t.Skip("no PROBE_URL")
	}
	cacheDir := t.TempDir()
	s, err := NewService(Config{CacheDir: cacheDir})
	if err != nil {
		t.Fatal(err)
	}
	entry := &streamEntry{
		seriesID:  "7666324135290620953",
		episodeID: "7666325712906751000",
		codec:     "bytevc1",
		url:       url,
		keyHex:    os.Getenv("PROBE_KEY"),
		protected: true,
	}
	m, err := s.loadParsedMoov(context.Background(), entry)
	if err != nil {
		t.Fatalf("loadParsedMoov: %v", err)
	}

	type item struct {
		kind string
		idx  int
		off  uint64
		size uint32
	}
	var all []item
	var vTotal, aTotal uint64
	vFirst, vLast := uint64(0), uint64(0)
	aFirst, aLast := uint64(0), uint64(0)

	if m.VideoTrack != nil {
		for i, smp := range m.VideoTrack.Samples {
			all = append(all, item{"v", i, smp.Offset, smp.Size})
			vTotal += uint64(smp.Size)
			if i == 0 {
				vFirst = smp.Offset
			}
			vLast = smp.Offset + uint64(smp.Size)
		}
	}
	if m.AudioTrack != nil {
		for i, smp := range m.AudioTrack.Samples {
			all = append(all, item{"a", i, smp.Offset, smp.Size})
			aTotal += uint64(smp.Size)
			if i == 0 {
				aFirst = smp.Offset
			}
			aLast = smp.Offset + uint64(smp.Size)
		}
	}

	sort.Slice(all, func(i, j int) bool { return all[i].off < all[j].off })

	transitions := 0
	for i := 1; i < len(all); i++ {
		if all[i].kind != all[i-1].kind {
			transitions++
		}
	}

	// 阶段 1 布局自检：BuildVirtualLayout 序列累加、无重叠、顺序与上游一致。
	layout := vmp4.BuildVirtualLayout(m)
	var layoutBytes uint64
	overlap := 0
	for i := range layout.Samples {
		s := &layout.Samples[i]
		layoutBytes += uint64(s.Size)
		if i > 0 && s.RelOffset < layout.Samples[i-1].RelOffset+uint64(layout.Samples[i-1].Size) {
			overlap++
		}
		if s.SrcOffset != all[i].off {
			t.Errorf("layout order mismatch at %d", i)
		}
	}
	t.Logf("layout samples=%d mdatBytes=%d overlap=%d", len(layout.Samples), layout.MdatBytes, overlap)
	if layout.MdatBytes != layoutBytes {
		t.Errorf("mdatBytes=%d != sum=%d", layout.MdatBytes, layoutBytes)
	}
	if overlap != 0 {
		t.Errorf("layout has %d overlapping samples", overlap)
	}

	t.Logf("duration_sec=%.2f", m.DurationSec)
	t.Logf("video samples=%d bytes=%d off=[%d,%d)", len(m.VideoTrack.Samples), vTotal, vFirst, vLast)
	if m.AudioTrack != nil {
		t.Logf("audio samples=%d bytes=%d off=[%d,%d)", len(m.AudioTrack.Samples), aTotal, aFirst, aLast)
	} else {
		t.Logf("audio samples=0 (no audio track)")
	}
	t.Logf("global samples=%d transitions=%d", len(all), transitions)
	if transitions <= 1 {
		t.Logf("layout=grouped (tracks laid out contiguously, not interleaved)")
	} else {
		t.Logf("layout=interleaved (audio/video samples mixed by offset)")
	}
	t.Log("first 16 by offset:")
	for i := 0; i < 16 && i < len(all); i++ {
		x := all[i]
		t.Logf("  [%d] %s idx=%d off=%d size=%d", i, x.kind, x.idx, x.off, x.size)
	}
	// 重叠/空洞自检：相邻样本偏移应不重叠
	for i := 1; i < len(all); i++ {
		if all[i].off < all[i-1].off+uint64(all[i-1].size) {
			t.Logf("OVERLAP at %d: %+v next %+v", i, all[i-1], all[i])
		}
	}

	// --- 阶段 2：生成明文渐进 moov，用 mp4ff 回解校验 ---
	moovLayout := vmp4.BuildVirtualLayout(m)
	moovBytes := vmp4.BuildProgressiveMoov(m, moovLayout)
	container := append(probeFtyp(), moovBytes...)
	f2, err := mp4.DecodeFile(bytes.NewReader(container), mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		t.Fatalf("decode generated moov: %v", err)
	}
	if f2.Moov == nil {
		t.Fatal("moov nil after decode")
	}
	if len(f2.Moov.Traks) != 2 {
		t.Fatalf("traks=%d want 2", len(f2.Moov.Traks))
	}

	moovStr := string(moovBytes)
	for _, bad := range []string{"sinf", "senc", "encv", "enca", "tenc", "mvex", "trex"} {
		if strings.Contains(moovStr, bad) {
			t.Errorf("generated moov should not contain %q", bad)
		}
	}

	checkTrack := func(tr *mp4.TrakBox, want int) {
		stbl := tr.Mdia.Minf.Stbl
		if int(stbl.Stsz.GetNrSamples()) != want {
			t.Errorf("stsz count=%d want=%d", stbl.Stsz.GetNrSamples(), want)
		}
		if len(stbl.Stco.ChunkOffset) != want {
			t.Errorf("stco count=%d want=%d", len(stbl.Stco.ChunkOffset), want)
		}
		if len(stbl.Stts.SampleCount) != want {
			t.Errorf("stts count=%d want=%d", len(stbl.Stts.SampleCount), want)
		}
	}
	for _, tr := range f2.Moov.Traks {
		switch tr.Mdia.Hdlr.HandlerType {
		case "vide":
			checkTrack(tr, len(m.VideoTrack.Samples))
		case "soun":
			checkTrack(tr, len(m.AudioTrack.Samples))
		}
	}

	v0 := moovLayout.ByTrack("video", 0)
	if v0 == nil {
		t.Fatal("video sample 0 missing in layout")
	}
	for _, tr := range f2.Moov.Traks {
		if tr.Mdia.Hdlr.HandlerType == "vide" {
			firstOff := uint64(tr.Mdia.Minf.Stbl.Stco.ChunkOffset[0])
			if firstOff != v0.VirtOffset {
				t.Errorf("first video stco=%d want=%d", firstOff, v0.VirtOffset)
			}
		}
	}
	t.Logf("stage2 moovLen=%d moovSize=%d totalBytes=%d", len(moovBytes), moovLayout.MoovSize, moovLayout.TotalBytes())
}

// probeFtyp 造一个最小合法 ftyp（28 字节），仅用于让 mp4ff 回解生成 moov。
func probeFtyp() []byte {
	var b bytes.Buffer
	var hdr [8]byte
	binary.BigEndian.PutUint32(hdr[0:4], 28)
	copy(hdr[4:8], "ftyp")
	b.Write(hdr[:])
	b.WriteString("mp41") // major brand
	var minor [4]byte
	b.Write(minor[:])
	b.WriteString("mp41") // compatible brands ×3
	b.WriteString("mp41")
	b.WriteString("isom")
	return b.Bytes()
}

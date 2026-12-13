//go:build windows

package vffmse

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

func dllDirOrSkip(t *testing.T) string {
	dllDir := os.Getenv("VFF_FFMPEG_DIR")
	if dllDir == "" {
		dllDir = `D:\Applications\mise\installs\ffmpeg\9.1.0\.mise-bins`
	}
	if _, err := os.Stat(filepath.Join(dllDir, binding.AvformatDLL)); err != nil {
		t.Skipf("ffmpeg dll not found in %s", dllDir)
	}
	return dllDir
}

// TestFragmentAndInit 封装层冒烟：开一路 demux，出 init 段与首个 media fragment，
// 按盒边界剥离并断言；拼合落盘供外部 ffprobe 识别。
func TestFragmentAndInit(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}

	dem, err := binding.OpenDemuxer(dllDir, mp4, binding.OpenConfig{})
	if err != nil {
		t.Fatalf("open demuxer: %v", err)
	}
	defer dem.Close()

	mux, err := NewFragmentMuxer(dem)
	if err != nil {
		t.Fatalf("new fragment muxer: %v", err)
	}
	init := mux.InitBytes()

	const maxFeed = 60
	feed := 0
	for feed < maxFeed {
		ret := dem.Lib().ReadFrame(dem.Ctx(), dem.Pkt())
		if ret < 0 {
			if int32(ret) == binding.ErrorEOF {
				break
			}
			t.Fatalf("read_frame: code %d", ret)
		}
		p := (*binding.AvPacket)(unsafe.Pointer(dem.Pkt()))
		inIdx := int(p.StreamIndex)
		if err := mux.WriteRawPacket(dem.Pkt(), inIdx); err != nil {
			dem.Lib().PacketUnref(dem.Pkt())
			t.Fatalf("write packet: %v", err)
		}
		// 丢弃轨未被 muxer 接管，需手动 unref；映射轨已被库复位。
		if inIdx < 0 || inIdx >= len(mux.mapping) || mux.mapping[inIdx] < 0 {
			dem.Lib().PacketUnref(dem.Pkt())
		}
		feed++
	}
	mux.Close()
	frag := mux.FragBytes()
	if len(init) == 0 {
		t.Fatal("init segment empty")
	}
	if len(frag) == 0 {
		t.Fatal("fragment empty")
	}

	initBoxes := boxTypes(init)
	fragBoxes := boxTypes(frag)
	t.Logf("init boxes=%v bytes=%d", initBoxes, len(init))
	t.Logf("frag  boxes=%v bytes=%d", fragBoxes, len(frag))

	if !hasBox(initBoxes, "ftyp") || !hasBox(initBoxes, "moov") {
		t.Fatal("init missing ftyp/moov")
	}
	if hasBox(initBoxes, "moof") {
		t.Fatal("init must not contain moof")
	}
	if !hasBox(fragBoxes, "moof") || !hasBox(fragBoxes, "mdat") {
		t.Fatal("fragment missing moof/mdat")
	}
	if hasBox(fragBoxes, "ftyp") || hasBox(fragBoxes, "moov") {
		t.Fatal("fragment must not repeat ftyp/moov")
	}

	// 拼合落盘，供外部 ffprobe 识别（init + 首个 fragment 应可解出视频帧）。
	out := filepath.Join("..", "..", "..", "bin", "spike_vffmse.mp4")
	_ = os.MkdirAll(filepath.Dir(out), 0o755)
	combined := append(append([]byte{}, init...), frag...)
	if err := os.WriteFile(out, combined, 0o644); err != nil {
		t.Fatalf("write spike mp4: %v", err)
	}
	t.Logf("combined spike written: %s (%d bytes)", out, len(combined))
}

func boxTypes(data []byte) []string {
	var types []string
	for _, b := range scanTopBoxes(data) {
		types = append(types, b.typ)
	}
	return types
}

func hasBox(types []string, want string) bool {
	for _, t := range types {
		if t == want {
			return true
		}
	}
	return false
}

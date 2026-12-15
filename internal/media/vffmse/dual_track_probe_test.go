//go:build windows

package vffmse

// 双 sb 路线离线探针：经内部 dualMuxer 装配，视频、音频各一个单轨 TrackFragmentMuxer，同一
// demuxer 循环里按轨分流喂包，各自产出独立 init（ftyp+moov）与 fragment（moof+mdat）。
// 本探针只落盘 + 盒类型/起点水位断言，不接 HTTP、不接前端；用于在前端双 sb 装配前坐实
// 分轨 fMP4 合法可解，并回归内部装配函数 newDualMuxer。

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

func TestDualTrackFragment(t *testing.T) {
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

	dual, err := newDualMuxer(dem)
	if err != nil {
		t.Fatalf("dual muxer: %v", err)
	}

	// 喂包前取双 init。
	vInit := dual.videoInit()
	aInit := dual.audioInit()

	const maxFeed = 120
	feed := 0
	for feed < maxFeed {
		ret := dem.Lib().ReadFrame(dem.Ctx(), dem.Pkt())
		if ret < 0 {
			if int32(ret) == binding.ErrorEOF {
				break
			}
			t.Fatalf("read_frame: code %d", ret)
		}
		took, err := dual.feed(dem, dem.Pkt())
		if err != nil {
			t.Fatalf("feed packet: %v", err)
		}
		if !took {
			dem.Lib().PacketUnref(dem.Pkt())
		}
		feed++
	}

	dual.close()
	vFrag := dual.videoFrag()
	aFrag := dual.audioFrag()

	t.Logf("sample=%s packets=%d video=%d audio=%d hasAudio=%v",
		filepath.Base(mp4), feed, dual.videoPackets, dual.audioPackets, dual.hasAudio())
	t.Logf("video init=%d bytes frag=%d bytes startDts=%.3f", len(vInit), len(vFrag), dual.videoStartDtsSec)
	if dual.hasAudio() {
		t.Logf("audio init=%d bytes frag=%d bytes startDts=%.3f", len(aInit), len(aFrag), dual.audioStartDtsSec)
	}

	// 视频轨断言。
	if len(vInit) == 0 || len(vFrag) == 0 {
		t.Fatal("video init/fragment empty")
	}
	vInitBoxes := boxTypes(vInit)
	vFragBoxes := boxTypes(vFrag)
	t.Logf("video init boxes=%v", vInitBoxes)
	t.Logf("video frag  boxes=%v", vFragBoxes)
	if !hasBox(vInitBoxes, "ftyp") || !hasBox(vInitBoxes, "moov") {
		t.Fatal("video init missing ftyp/moov")
	}
	if hasBox(vInitBoxes, "moof") {
		t.Fatal("video init must not contain moof")
	}
	if !hasBox(vFragBoxes, "moof") || !hasBox(vFragBoxes, "mdat") {
		t.Fatal("video fragment missing moof/mdat")
	}
	if hasBox(vFragBoxes, "ftyp") || hasBox(vFragBoxes, "moov") {
		t.Fatal("video fragment must not repeat ftyp/moov")
	}

	// 音频轨断言（有音频轨时）。
	if dual.hasAudio() {
		if len(aInit) == 0 || len(aFrag) == 0 {
			t.Fatal("audio init/fragment empty")
		}
		aInitBoxes := boxTypes(aInit)
		aFragBoxes := boxTypes(aFrag)
		t.Logf("audio init boxes=%v", aInitBoxes)
		t.Logf("audio frag  boxes=%v", aFragBoxes)
		if !hasBox(aInitBoxes, "ftyp") || !hasBox(aInitBoxes, "moov") {
			t.Fatal("audio init missing ftyp/moov")
		}
		if !hasBox(aFragBoxes, "moof") || !hasBox(aFragBoxes, "mdat") {
			t.Fatal("audio fragment missing moof/mdat")
		}
	}

	// 拼合落盘，供外部 ffprobe 分别识别视频轨 / 音频轨。
	_ = os.MkdirAll(filepath.Join("..", "..", "..", "bin"), 0o755)
	vOut := filepath.Join("..", "..", "..", "bin", "dual_video.mp4")
	if err := os.WriteFile(vOut, append(append([]byte{}, vInit...), vFrag...), 0o644); err != nil {
		t.Fatalf("write video spike: %v", err)
	}
	t.Logf("video spike written: %s", vOut)
	if dual.hasAudio() {
		aOut := filepath.Join("..", "..", "..", "bin", "dual_audio.mp4")
		if err := os.WriteFile(aOut, append(append([]byte{}, aInit...), aFrag...), 0o644); err != nil {
			t.Fatalf("write audio spike: %v", err)
		}
		t.Logf("audio spike written: %s", aOut)
	}
}

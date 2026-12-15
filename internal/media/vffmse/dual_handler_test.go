//go:build windows

package vffmse

import (
	"net/http/httptest"
	"strconv"
	"testing"
)

// TestServeDualPipelineLocalMP4 dual 双块出口离线冒烟：init 双 init 块、play 双 frag 块，
// 长度头与分轨盒类型正确；与旧混装通路并存，不改旧测试。
func TestServeDualPipelineLocalMP4(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}

	m := NewManager(discardBackend{}, dllDir)
	src := Source{URL: mp4, EpisodeID: "dual-smoke", KeyHex: ""}

	// init：[视频 init][音频 init]，两块各自 ftyp+moov，frag 不参与。
	ri := httptest.NewRecorder()
	m.ServeDualInit(ri, httptest.NewRequest("GET", "/dual_init", nil), src)
	if ri.Code != 200 {
		t.Fatalf("dual init status=%d", ri.Code)
	}
	vBytes, _ := strconv.Atoi(ri.Header().Get("X-Video-Bytes"))
	aBytes, _ := strconv.Atoi(ri.Header().Get("X-Audio-Bytes"))
	if vBytes <= 0 || aBytes <= 0 {
		t.Fatalf("init lengths v=%d a=%d", vBytes, aBytes)
	}
	body := ri.Body.Bytes()
	if len(body) != vBytes+aBytes {
		t.Fatalf("init body=%d != v+a=%d", len(body), vBytes+aBytes)
	}
	vInit := boxTypes(body[:vBytes])
	aInit := boxTypes(body[vBytes:])
	if !hasBox(vInit, "ftyp") || !hasBox(vInit, "moov") {
		t.Fatalf("video init boxes=%v", vInit)
	}
	if !hasBox(aInit, "ftyp") || !hasBox(aInit, "moov") {
		t.Fatalf("audio init boxes=%v", aInit)
	}
	t.Logf("dual init v=%d %v a=%d %v", vBytes, vInit, aBytes, aInit)

	// play：[视频 frag][音频 frag]，不含 ftyp/moov。
	rp := httptest.NewRecorder()
	m.ServeDualPlay(rp, httptest.NewRequest("GET", "/dual_play?seek_pts=0", nil), src, 0, -1)
	if rp.Code != 200 {
		t.Fatalf("dual play status=%d body=%s", rp.Code, rp.Body.String())
	}
	pvBytes, _ := strconv.Atoi(rp.Header().Get("X-Video-Bytes"))
	paBytes, _ := strconv.Atoi(rp.Header().Get("X-Audio-Bytes"))
	if pvBytes <= 0 {
		t.Fatalf("play video bytes=%d", pvBytes)
	}
	pBody := rp.Body.Bytes()
	if len(pBody) != pvBytes+paBytes {
		t.Fatalf("play body=%d != v+a=%d", len(pBody), pvBytes+paBytes)
	}
	vFrag := boxTypes(pBody[:pvBytes])
	if !hasBox(vFrag, "moof") || !hasBox(vFrag, "mdat") {
		t.Fatalf("video frag boxes=%v", vFrag)
	}
	if paBytes > 0 {
		aFrag := boxTypes(pBody[pvBytes:])
		if !hasBox(aFrag, "moof") || !hasBox(aFrag, "mdat") {
			t.Fatalf("audio frag boxes=%v", aFrag)
		}
	}
	if vStart := rp.Header().Get("X-Video-Start-Dts-Sec"); vStart == "" {
		t.Fatal("missing video start dts header")
	}
	t.Logf("dual play v=%d %v a=%d boxes vStart=%s", pvBytes, vFrag, paBytes,
		rp.Header().Get("X-Video-Start-Dts-Sec"))
}

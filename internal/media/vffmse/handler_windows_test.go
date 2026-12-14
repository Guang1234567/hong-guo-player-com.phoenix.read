//go:build windows

package vffmse

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

type discardBackend struct{}

func (discardBackend) Logf(string, ...any) {}

func (discardBackend) ParsedMoovVffMse(context.Context, Source) (*mp4box.ParsedMp4, error) {
	return nil, errors.New("test: no parsed table")
}

// TestServePipelineLocalMP4 通路冒烟：经 Manager.ServeInit / ServePlay 走完整 HTTP
// 包装，用本机明文 mp4 验证 init 段盒与按需按秒 seek 后首片 moof+mdat 产出正常。
// 无 dll / 无样本自动 skip。
func TestServePipelineLocalMP4(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}

	m := NewManager(discardBackend{}, dllDir)
	src := Source{URL: mp4, EpisodeID: "pipeline-smoke", KeyHex: ""}

	// init 段：ftyp + moov，不含 moof。
	ri := httptest.NewRecorder()
	m.ServeInit(ri, httptest.NewRequest("GET", "/init", nil), src)
	if ri.Code != 200 {
		t.Fatalf("init status=%d", ri.Code)
	}
	initBoxes := boxTypes(ri.Body.Bytes())
	if !hasBox(initBoxes, "ftyp") || !hasBox(initBoxes, "moov") {
		t.Fatalf("init boxes=%v", initBoxes)
	}
	if hasBox(initBoxes, "moof") {
		t.Fatalf("init must not contain moof: %v", initBoxes)
	}

	// 从开头按需取一片：moof + mdat，不含 ftyp/moov。
	rf := httptest.NewRecorder()
	m.ServePlay(rf, httptest.NewRequest("GET", "/play?seek_pts=0", nil), src, 0, -1)
	if rf.Code != 200 {
		t.Fatalf("play status=%d body=%s", rf.Code, rf.Body.String())
	}
	fragBoxes := boxTypes(rf.Body.Bytes())
	if !hasBox(fragBoxes, "moof") || !hasBox(fragBoxes, "mdat") {
		t.Fatalf("play boxes=%v", fragBoxes)
	}
	if hasBox(fragBoxes, "ftyp") || hasBox(fragBoxes, "moov") {
		t.Fatalf("play must not repeat ftyp/moov: %v", fragBoxes)
	}
	t.Logf("init bytes=%d play0 boxes=%v bytes=%d", ri.Body.Len(), fragBoxes, rf.Body.Len())

	// 中段按需取一片。
	rm := httptest.NewRecorder()
	m.ServePlay(rm, httptest.NewRequest("GET", "/play?seek_pts=15", nil), src, 15, -1)
	if rm.Code != 200 {
		t.Fatalf("play mid status=%d body=%s", rm.Code, rm.Body.String())
	}
	midBoxes := boxTypes(rm.Body.Bytes())
	if !hasBox(midBoxes, "moof") || !hasBox(midBoxes, "mdat") {
		t.Fatalf("play mid boxes=%v", midBoxes)
	}
	t.Logf("play mid boxes=%v bytes=%d", midBoxes, rm.Body.Len())
}

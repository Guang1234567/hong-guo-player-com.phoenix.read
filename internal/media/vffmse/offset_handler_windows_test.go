//go:build windows

// 外部测试包：single/dual offset 两条旧通路的 HTTP 包装层冒烟测试。
// 子包反过来 import 父包 vffmse，白盒测试包无法再 import 子包（import cycle），故这里用
// 外部测试包 vffmse_test，经子包导出的 NewManager(base) 接桥调用；盒类型判定与 skip 辅助件
// 在本文件内联一份精简副本，不依赖父包私有符号。
package vffmse_test

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse/dual_buf_offset"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vffmse/single_buf_offset"
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// discardBackend 测试回落后端：日志丢弃，样本表返回错误（走库内现场 seek 路径）。
type discardBackend struct{}

func (discardBackend) Logf(string, ...any) {}

func (discardBackend) ParsedMoovVffMse(context.Context, vffmse.Source) (*mp4box.ParsedMp4, error) {
	return nil, errors.New("test: no parsed table")
}

func dllDirOrSkip(t *testing.T) string {
	t.Helper()
	dllDir := os.Getenv("VFF_FFMPEG_DIR")
	if dllDir == "" {
		dllDir = `D:\Applications\mise\installs\ffmpeg\9.1.0\.mise-bins`
	}
	if _, err := os.Stat(filepath.Join(dllDir, binding.AvformatDLL)); err != nil {
		t.Skipf("ffmpeg dll not found in %s", dllDir)
	}
	return dllDir
}

func findLocalMP4(t *testing.T) string {
	t.Helper()
	root := filepath.Join(os.Getenv("USERPROFILE"), "Downloads", "huo_guo_downloads")
	entries, err := os.ReadDir(root)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(root, e.Name())
		files, _ := os.ReadDir(dir)
		for _, f := range files {
			if filepath.Ext(f.Name()) == ".mp4" {
				return filepath.Join(dir, f.Name())
			}
		}
	}
	return ""
}

// scanTopBoxTypes 只取顶层 MP4 盒类型（size=1 取 64 位 largesize；size=0 到尾）。
func scanTopBoxTypes(data []byte) []string {
	var types []string
	off := 0
	for off+8 <= len(data) {
		size := binary.BigEndian.Uint32(data[off : off+4])
		typ := string(data[off+4 : off+8])
		header := 8
		switch {
		case size == 1:
			if off+16 > len(data) {
				break
			}
			size = uint32(binary.BigEndian.Uint64(data[off+8 : off+16]))
			header = 16
		case size == 0:
			size = uint32(len(data) - off)
		}
		if size < uint32(header) || off+int(size) > len(data) {
			break
		}
		types = append(types, typ)
		off += int(size)
	}
	return types
}

func hasBox(types []string, want string) bool {
	for _, x := range types {
		if x == want {
			return true
		}
	}
	return false
}

// TestSingleOffsetPipelineLocalMP4 单 SB offset 通路冒烟：init 段 ftyp+moov，按需按秒 seek
// 后首片 / 中段片 moof+mdat，回传起点 DTS 秒头；无 dll / 无样本自动 skip。
func TestSingleOffsetPipelineLocalMP4(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}

	base := vffmse.NewManager(discardBackend{}, dllDir)
	m := single_buf_offset.NewManager(base)
	src := vffmse.Source{URL: mp4, EpisodeID: "single-offset-smoke", KeyHex: ""}

	// init 段：ftyp + moov，不含 moof。
	ri := httptest.NewRecorder()
	m.ServeInit(ri, httptest.NewRequest("GET", "/init", nil), src)
	if ri.Code != 200 {
		t.Fatalf("init status=%d", ri.Code)
	}
	initBoxes := scanTopBoxTypes(ri.Body.Bytes())
	if !hasBox(initBoxes, "ftyp") || !hasBox(initBoxes, "moov") {
		t.Fatalf("init boxes=%v", initBoxes)
	}
	if hasBox(initBoxes, "moof") {
		t.Fatalf("init must not contain moof: %v", initBoxes)
	}

	// 从开头取一片：moof + mdat，不含 ftyp/moov。
	rf := httptest.NewRecorder()
	m.ServePlay(rf, httptest.NewRequest("GET", "/play?seek_pts=0", nil), src, 0, -1)
	if rf.Code != 200 {
		t.Fatalf("play status=%d body=%s", rf.Code, rf.Body.String())
	}
	fragBoxes := scanTopBoxTypes(rf.Body.Bytes())
	if !hasBox(fragBoxes, "moof") || !hasBox(fragBoxes, "mdat") {
		t.Fatalf("play boxes=%v", fragBoxes)
	}
	if hasBox(fragBoxes, "ftyp") || hasBox(fragBoxes, "moov") {
		t.Fatalf("play must not repeat ftyp/moov: %v", fragBoxes)
	}
	if rf.Header().Get("X-Seg-Start-Dts-Sec") == "" {
		t.Fatal("missing segment start dts header")
	}
	t.Logf("init bytes=%d play0 boxes=%v bytes=%d startDts=%s",
		ri.Body.Len(), fragBoxes, rf.Body.Len(), rf.Header().Get("X-Seg-Start-Dts-Sec"))

	// 中段取一片。
	rm := httptest.NewRecorder()
	m.ServePlay(rm, httptest.NewRequest("GET", "/play?seek_pts=15", nil), src, 15, -1)
	if rm.Code != 200 {
		t.Fatalf("play mid status=%d body=%s", rm.Code, rm.Body.String())
	}
	midBoxes := scanTopBoxTypes(rm.Body.Bytes())
	if !hasBox(midBoxes, "moof") || !hasBox(midBoxes, "mdat") {
		t.Fatalf("play mid boxes=%v", midBoxes)
	}
	t.Logf("play mid boxes=%v bytes=%d", midBoxes, rm.Body.Len())
}

// TestDualOffsetPipelineLocalMP4 双 SB offset 通路冒烟：init 双 init 块、play 双 frag 块，
// 长度头与分轨盒类型正确，回传各轨起点 DTS 秒头；无 dll / 无样本自动 skip。
func TestDualOffsetPipelineLocalMP4(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}

	base := vffmse.NewManager(discardBackend{}, dllDir)
	m := dual_buf_offset.NewManager(base)
	src := vffmse.Source{URL: mp4, EpisodeID: "dual-offset-smoke", KeyHex: ""}

	// init：[视频 init][音频 init]，两块各自 ftyp+moov。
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
	vInit := scanTopBoxTypes(body[:vBytes])
	aInit := scanTopBoxTypes(body[vBytes:])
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
	vFrag := scanTopBoxTypes(pBody[:pvBytes])
	if !hasBox(vFrag, "moof") || !hasBox(vFrag, "mdat") {
		t.Fatalf("video frag boxes=%v", vFrag)
	}
	if paBytes > 0 {
		aFrag := scanTopBoxTypes(pBody[pvBytes:])
		if !hasBox(aFrag, "moof") || !hasBox(aFrag, "mdat") {
			t.Fatalf("audio frag boxes=%v", aFrag)
		}
	}
	if rp.Header().Get("X-Video-Start-Dts-Sec") == "" {
		t.Fatal("missing video start dts header")
	}
	t.Logf("dual play v=%d %v a=%d vStart=%s", pvBytes, vFrag, paBytes,
		rp.Header().Get("X-Video-Start-Dts-Sec"))
}

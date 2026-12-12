//go:build windows

package vff

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// TestRemuxLocalMP4 阶段 3 通路冒烟：打开本机明文 mp4，经库内 muxer 重封装成
// fMP4 字节流落到内存缓冲，核对 init 段（ftyp/moov）与分片（moof）产出。
// 无 dll / 无本地样本时自动 skip，不影响其他平台与 CI。
func TestRemuxLocalMP4(t *testing.T) {
	dllDir := os.Getenv("VFF_FFMPEG_DIR")
	if dllDir == "" {
		dllDir = `D:\Applications\mise\installs\ffmpeg\9.1.0\.mise-bins`
	}
	if _, err := os.Stat(filepath.Join(dllDir, binding.AvformatDLL)); err != nil {
		t.Skipf("ffmpeg dll not found in %s", dllDir)
	}

	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}

	dem, err := binding.OpenDemuxer(dllDir, mp4, binding.OpenConfig{})
	if err != nil {
		t.Fatalf("open demuxer: %v", err)
	}
	defer dem.Close()

	var buf bytes.Buffer
	mux, err := NewMuxer(dem, &buf)
	if err != nil {
		t.Fatalf("new muxer: %v", err)
	}
	anchors := newAnchorTable()
	mux.anchors = anchors

	if err := RemuxAndClose(dem, mux); err != nil {
		t.Fatalf("remux: %v", err)
	}

	out := buf.Bytes()
	t.Logf("sample=%s remuxed bytes=%d anchors=%d outPos=%d",
		filepath.Base(mp4), len(out), anchors.len(), mux.OutPos())
	for i, a := range anchors.entries {
		if i >= 5 {
			break
		}
		t.Logf("anchor[%d] out=%d srcPos=%d ptsUs=%d stream=%d", i, a.outOffset, a.srcPos, a.ptsUs, a.streamIdx)
	}
	if len(out) == 0 {
		t.Fatal("empty remux output")
	}
	if !bytes.Contains(out, []byte("ftyp")) {
		t.Fatal("output missing ftyp box")
	}
	if !bytes.Contains(out, []byte("moov")) {
		t.Fatal("output missing moov box (init segment)")
	}
	if !bytes.Contains(out, []byte("moof")) {
		t.Fatal("output missing moof fragment (fMP4)")
	}
}

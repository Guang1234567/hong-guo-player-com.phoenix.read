//go:build windows

package vffmse

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// TestProbeLocalMP4 阶段 1 spike：懒加载 ffmpeg dll，打开本机已落盘的明文 mp4，
// 读取前若干包，核对视频/音频流下标、流数、包大小、关键帧与时间戳读数是否正常。
// 无 dll / 无本地样本时自动 skip，不影响其他平台与 CI。
func TestProbeLocalMP4(t *testing.T) {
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

	rep, err := Probe(dllDir, mp4, "", 50)
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}

	t.Logf("sample=%s", filepath.Base(mp4))
	t.Logf("avformat version=0x%06x packets=%d video=%d audio=%d streams=%d",
		rep.Version, rep.Packets, rep.VideoIdx, rep.AudioIdx, len(rep.Streams))
	for idx, st := range rep.Streams {
		t.Logf("  stream %d: packets=%d bytes=%d keyframes=%d firstPTS=%d lastPTS=%d tb=%d/%d",
			idx, st.Packets, st.Bytes, st.KeyFrames, st.FirstPTS, st.LastPTS, st.TBNum, st.TBDen)
	}
	if rep.Packets == 0 {
		t.Fatal("no packet read")
	}
	if rep.VideoIdx < 0 {
		t.Fatal("video stream not found")
	}
}

func findLocalMP4(t *testing.T) string {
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

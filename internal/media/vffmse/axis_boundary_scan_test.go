//go:build windows

package vffmse

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// TestScanAxisBoundary 离线扫描本地全部落盘 mp4，为「负 ctts / elst 起点偏移」边界
// 找候选样本：
//   - 负 ctts：某帧 pts-dts < 0（MOV 内 dts_shift>0，库查索引前要把入参 PTS 折减 dts_shift）；
//   - 起点偏移：AVStream.start_time != 0，或首包 pts/dts 起点不齐（elst / min_corrected_pts≠0 迹象）。
//
// 只读流、不 seek，不修改样本；每轨限读前若干视频包，避免长片拖慢扫描。
func TestScanAxisBoundary(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	root := filepath.Join(os.Getenv("USERPROFILE"), "Downloads", "huo_guo_downloads")

	var files []string
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && filepath.Ext(d.Name()) == ".mp4" {
			files = append(files, p)
		}
		return nil
	})
	// 离线合成对照样本（env VFFMSE_PROBE_EXTRA 逗号分隔路径），用于制造负 ctts / 非零折减。
	for _, extra := range filepath.SplitList(os.Getenv("VFFMSE_PROBE_EXTRA")) {
		if extra != "" {
			files = append(files, extra)
		}
	}
	if len(files) == 0 {
		t.Skip("no local mp4 sample")
	}
	t.Logf("scan %d sample(s)", len(files))

	for _, f := range files {
		scanBoundaryOne(t, dllDir, f)
	}
}

func scanBoundaryOne(t *testing.T, dllDir, url string) {
	base := filepath.Base(url)
	dem, err := binding.OpenDemuxer(dllDir, url, binding.OpenConfig{})
	if err != nil {
		t.Logf("%-40s open ERR %v", base, err)
		return
	}
	defer dem.Close()

	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		t.Logf("%-40s no video: %v", base, err)
		return
	}
	tbNum, tbDen := streamTimeBase(dem, vIdx)

	// 流层 start_time（elst 平移的可观测代理；MOVStreamContext 内部 min_corrected_pts 未镜像）。
	var streamStart int64 = binding.NoptsValue
	if ctx := (*binding.AvFormatContext)(unsafe.Pointer(dem.Ctx())); ctx != nil {
		if st := inputStreamAt(ctx, uint32(vIdx)); st != nil {
			streamStart = st.StartTime
		}
	}

	var minOff, maxOff int64
	haveOff := false
	var firstDts, firstPts int64 = binding.NoptsValue, binding.NoptsValue
	frames := 0
	const capFrames = 1200

	for {
		pkt, err := dem.ReadPacket()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Logf("%-40s read ERR %v", base, err)
			return
		}
		if pkt.StreamIndex != vIdx {
			continue
		}
		if firstDts == binding.NoptsValue {
			firstDts, firstPts = pkt.DTS, pkt.PTS
		}
		off := pkt.PTS - pkt.DTS
		if !haveOff {
			minOff, maxOff, haveOff = off, off, true
		} else {
			if off < minOff {
				minOff = off
			}
			if off > maxOff {
				maxOff = off
			}
		}
		frames++
		if frames >= capFrames {
			break
		}
	}

	flags := ""
	if haveOff && minOff < 0 {
		flags += " NEG_CTTS"
	}
	if streamStart != binding.NoptsValue && streamStart != 0 {
		flags += " NONZERO_START"
	}
	if firstPts != binding.NoptsValue && firstPts < 0 {
		flags += " NEG_PTS0"
	}

	t.Logf("%-40s tb=%d/%d frames=%d start=%d ctsOff=%d..%d first dts=%d pts=%d%s",
		base, tbNum, tbDen, frames, streamStart, minOff, maxOff, firstDts, firstPts, flags)
}

//go:build windows

package vffmse

import (
	"io"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// probeKeyFrame 关键帧基线表（流 time_base 原始刻度）。
type probeKeyFrame struct {
	dts int64
	pts int64
}

// TestSeekPTSBackwardFeasible 实测论证：对齐 mpv 的「PTS + BACKWARD」喂法在本样本上
// 是否落到「不晚于目标呈现时刻的当前 GOP 关键帧」。基线是顺序读出的关键帧表本身：
// 目标夹在 KEY[1] 与 KEY[2] 之间时，BACKWARD 正确落点应为 KEY[1]。
//
// 对照组：PTS 前向、DTS BACKWARD、DTS 前向，以及 mpv 默认的 stream=-1 / 微秒路径。
func TestSeekPTSBackwardFeasible(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}

	dem, err := binding.OpenDemuxer(dllDir, mp4, binding.OpenConfig{})
	if err != nil {
		t.Fatalf("open sample: %v", err)
	}
	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		t.Fatalf("video stream: %v", err)
	}
	tbNum, tbDen := streamTimeBase(dem, vIdx)

	var keys []probeKeyFrame
	for {
		pkt, err := dem.ReadPacket()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("collect read: %v", err)
		}
		if pkt.StreamIndex != vIdx {
			continue
		}
		if pkt.KeyFrame {
			keys = append(keys, probeKeyFrame{dts: pkt.DTS, pts: pkt.PTS})
		}
		if len(keys) >= 8 {
			break
		}
	}
	dem.Close()

	if len(keys) < 3 {
		t.Fatalf("need at least 3 keyframes, got %d", len(keys))
	}
	for i, k := range keys {
		t.Logf("KEY[%d] dts=%d pts=%d ctsoff=%d dtsSec=%.3f ptsSec=%.3f",
			i, k.dts, k.pts, k.pts-k.dts,
			axisSec(k.dts, tbNum, tbDen), axisSec(k.pts, tbNum, tbDen))
	}

	k1, k2 := keys[1], keys[2]
	// 目标取两关键帧呈现轴中点：PTS 中点与 DTS 中点分别作为两条轴的入参刻度。
	goalPts := (k1.pts + k2.pts) / 2
	goalDts := (k1.dts + k2.dts) / 2
	t.Logf("goal between KEY[1] and KEY[2]: pts=%d (%.3fs) dts=%d (%.3fs)",
		goalPts, axisSec(goalPts, tbNum, tbDen),
		goalDts, axisSec(goalDts, tbNum, tbDen))

	locate := func(dts, pts int64) int {
		for i, k := range keys {
			if k.dts == dts || k.pts == pts {
				return i
			}
		}
		return -1
	}

	run := func(label string, stream int, ts int64, flags int) {
		d, err := binding.OpenDemuxer(dllDir, mp4, binding.OpenConfig{})
		if err != nil {
			t.Fatalf("%s open: %v", label, err)
		}
		defer d.Close()
		vi, _ := d.VideoStreamIndex()
		if err := d.Seek(stream, ts, flags); err != nil {
			t.Logf("%s | seek err: %v", label, err)
			return
		}
		d.Flush()
		for {
			pkt, err := d.ReadPacket()
			if err == io.EOF {
				t.Logf("%s | EOF, no video packet", label)
				return
			}
			if err != nil {
				t.Fatalf("%s read: %v", label, err)
			}
			if pkt.StreamIndex != vi {
				continue
			}
			idx := locate(pkt.DTS, pkt.PTS)
			t.Logf("%s | -> KEY[%d] dts=%d pts=%d ctsoff=%d dtsSec=%.3f ptsSec=%.3f",
				label, idx, pkt.DTS, pkt.PTS, pkt.PTS-pkt.DTS,
				axisSec(pkt.DTS, tbNum, tbDen), axisSec(pkt.PTS, tbNum, tbDen))
			return
		}
	}

	t.Log("== path A: stream=vIdx, stream time_base integer ==")
	run("PTS BACKWARD", vIdx, goalPts, binding.SeekBackward)
	run("PTS fwd     ", vIdx, goalPts, 0)
	run("DTS BACKWARD", vIdx, goalDts, binding.SeekBackward)
	run("DTS fwd     ", vIdx, goalDts, 0)

	// mpv 默认路径：参考流 -1，AV_TIME_BASE 微秒，PTS + BACKWARD。
	us := func(v int64) int64 {
		return int64(axisSec(v, tbNum, tbDen) * float64(binding.TimeBase))
	}
	t.Log("== path B: stream=-1, AV_TIME_BASE microseconds (mpv default) ==")
	run("PTS us BACKWARD", -1, us(goalPts), binding.SeekBackward)
	run("DTS us BACKWARD", -1, us(goalDts), binding.SeekBackward)
}

//go:build windows

package vffmse

import (
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// TestSeekAxisOnCorrectedSample 在「库内折减非零」样本上对照 PTS/DTS 喂库落点。
//
// 触发条件（mov.c）：视频首帧最正 pts 减空编辑后仍 >0，库把索引 DTS 整体减
// min_corrected_pts 让首 pts 归零（日志 "Offset DTS by N"）；seek 入参先折减
// (min_corrected_pts + dts_shift) 才查 DTS 索引。本探针用离线合成 B 帧片触发
// min_corrected_pts=1024，在多类目标上观测：
//   - 喂 PTS（契约轴）+ BACKWARD 是否落到当前 GOP；
//   - 误喂 DTS 是否被二次折减、回退上一 GOP；
//   - mpv 默认的 stream=-1 / 微秒路径是否与 vIdx 刻度路径同结论。
//
// 源优先 env VFFMSE_PROBE_EXTRA（合成片），否则回退本地明文（折减≈0，作对照基线）。
func TestSeekAxisOnCorrectedSample(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	mp4 := os.Getenv("VFFMSE_PROBE_EXTRA")
	if mp4 == "" {
		mp4 = findLocalMP4(t)
	}
	if mp4 == "" {
		t.Skip("no sample")
	}
	t.Logf("sample=%s", filepath.Base(mp4))

	dem, err := binding.OpenDemuxer(dllDir, mp4, binding.OpenConfig{})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		t.Fatalf("video: %v", err)
	}
	tbNum, tbDen := streamTimeBase(dem, vIdx)

	var keys []probeKeyFrame
	for {
		pkt, err := dem.ReadPacket()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("collect: %v", err)
		}
		if pkt.StreamIndex != vIdx {
			continue
		}
		if pkt.KeyFrame {
			keys = append(keys, probeKeyFrame{dts: pkt.DTS, pts: pkt.PTS})
		}
		if len(keys) >= 64 {
			break
		}
	}
	dem.Close()

	if len(keys) < 3 {
		t.Fatalf("need >=3 keyframes, got %d", len(keys))
	}
	for i, k := range keys {
		t.Logf("KEY[%d] dts=%d pts=%d ctsoff=%d dtsSec=%.3f ptsSec=%.3f",
			i, k.dts, k.pts, k.pts-k.dts,
			axisSec(k.dts, tbNum, tbDen), axisSec(k.pts, tbNum, tbDen))
	}

	locate := func(dts, pts int64) int {
		for i, k := range keys {
			if k.dts == dts || k.pts == pts {
				return i
			}
		}
		return -1
	}

	frame := int64(512)
	type goal struct {
		name     string
		pts, dts int64
	}
	var goals []goal
	addNear := func(label string, k probeKeyFrame) {
		goals = append(goals, goal{label + " near-start", k.pts + frame, k.dts + frame})
	}
	addMid := func(label string, a, b probeKeyFrame) {
		goals = append(goals, goal{label + " mid", (a.pts + b.pts) / 2, (a.dts + b.dts) / 2})
	}
	addNear("K0", keys[0])
	addMid("K1/K2", keys[1], keys[2])
	addNear("K1", keys[1])
	if len(keys) >= 5 {
		addMid("K3/K4", keys[3], keys[4])
	}
	if n := len(keys); n >= 3 {
		addMid("tail", keys[n-2], keys[n-1])
		addNear("tail", keys[n-2])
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
				t.Logf("%s | EOF", label)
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

	us := func(v int64) int64 {
		return int64(axisSec(v, tbNum, tbDen) * float64(binding.TimeBase))
	}

	for _, g := range goals {
		t.Logf("== goal %s: pts=%d (%.3fs) dts=%d (%.3fs) ==",
			g.name, g.pts, axisSec(g.pts, tbNum, tbDen),
			g.dts, axisSec(g.dts, tbNum, tbDen))
		run("A PTS BACKWARD", vIdx, g.pts, binding.SeekBackward)
		run("A DTS BACKWARD", vIdx, g.dts, binding.SeekBackward)
		run("B PTS us BACK ", -1, us(g.pts), binding.SeekBackward)
		run("B DTS us BACK ", -1, us(g.dts), binding.SeekBackward)
		// 前向 flags=0 对照：找 ≥门槛 的首个关键帧。
		run("A PTS fwd     ", vIdx, g.pts, 0)
		run("A DTS fwd     ", vIdx, g.dts, 0)
	}
}

//go:build windows

package vffmse

import (
	"io"
	"os"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// seekAxisFrame 采集到的基准视频帧，时间戳均为流 time_base 原始整数刻度。
type seekAxisFrame struct {
	dts    int64
	pts    int64
	key    bool
	ctsoff int64 // pts - dts 刻度（composition offset 的流内差）
}

func axisSec(v int64, num, den int) float64 {
	if v == binding.NoptsValue || den <= 0 {
		return -1
	}
	n := num
	if n <= 0 {
		n = 1
	}
	return float64(v*int64(n)) / float64(den)
}

// probeSource 决定本次探针打开的源：
//   - env VFFMSE_PROBE_URL 非空：走远程 CENC 加密流，VFFMSE_PROBE_KEY 为 16 字节 hex，
//     经库内 decryption_key 解密打开（对照 #153 补充：解封后时间轴行为是否与明文一致）；
//   - 否则回退本地已落盘的明文 mp4（常规回归路径）。
func probeSource(t *testing.T) (url, keyHex, label string) {
	if u := os.Getenv("VFFMSE_PROBE_URL"); u != "" {
		return u, os.Getenv("VFFMSE_PROBE_KEY"), "remote-cenc"
	}
	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}
	return mp4, "", "local-clear"
}

// axisCase 在新会话内 seek 后读回首条视频包，打印落点 DTS/PTS/关键帧。
// stream=vIdx：ts 按视频流 time_base 整数刻度（基准整数直接喂，不再二次折算）；
// stream=-1：ts 按 AV_TIME_BASE 微秒（mpv demux_seek_lavf 走的默认参考流路径）。
func axisCase(t *testing.T, dllDir, url, keyHex, label string, stream int, ts int64, flags int) {
	dem, err := binding.OpenDemuxer(dllDir, url, binding.OpenConfig{KeyHex: keyHex})
	if err != nil {
		t.Fatalf("%s open: %v", label, err)
	}
	defer dem.Close()

	realVIdx, err := dem.VideoStreamIndex()
	if err != nil {
		t.Fatalf("%s video stream: %v", label, err)
	}
	tbNum, tbDen := streamTimeBase(dem, realVIdx)

	if err := dem.Seek(stream, ts, flags); err != nil {
		t.Logf("%s | seek err: %v", label, err)
		return
	}
	dem.Flush()

	for {
		pkt, err := dem.ReadPacket()
		if err == io.EOF {
			t.Logf("%s EOF, no video packet", label)
			return
		}
		if err != nil {
			t.Fatalf("%s read: %v", label, err)
		}
		if pkt.StreamIndex != realVIdx {
			continue
		}
		t.Logf("%s | landed dts=%d pts=%d key=%v ctsoff=%d tb=%d/%d dtsSec=%.3f ptsSec=%.3f",
			label, pkt.DTS, pkt.PTS, pkt.KeyFrame, pkt.PTS-pkt.DTS, tbNum, tbDen,
			axisSec(pkt.DTS, tbNum, tbDen), axisSec(pkt.PTS, tbNum, tbDen))
		return
	}
}

// TestSeekAxisPtsVsDts 只读对照探针：同一基准关键帧 / 中间非关键帧，分别用 DTS、PTS
// 刻度喂库，前向(flags=0) 与 BACKWARD 各一组；覆盖 vIdx 流 time_base 路径与 -1 微秒路径。
// 远程 CENC 源下额外核对解封后首段 PTS−DTS（ctts）范围是否与本地明文样本一致。
func TestSeekAxisPtsVsDts(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	url, keyHex, label := probeSource(t)
	t.Logf("source=%s keyHexLen=%d", label, len(keyHex))

	// ---- 采集基准：首关键帧 K0、第二关键帧 K1、夹在二者之间的中间帧 M ----
	dem, err := binding.OpenDemuxer(dllDir, url, binding.OpenConfig{KeyHex: keyHex})
	if err != nil {
		t.Fatalf("open sample: %v", err)
	}
	vIdx, err := dem.VideoStreamIndex()
	if err != nil {
		t.Fatalf("video stream: %v", err)
	}
	tbNum, tbDen := streamTimeBase(dem, vIdx)

	var k0, k1, mid *seekAxisFrame
	offMin, offMax := int64(0), int64(0)
	haveOff := false
	read := 0
collect:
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
		off := pkt.PTS - pkt.DTS
		if !haveOff {
			offMin, offMax, haveOff = off, off, true
		} else if read < 60 {
			if off < offMin {
				offMin = off
			}
			if off > offMax {
				offMax = off
			}
		}
		f := &seekAxisFrame{dts: pkt.DTS, pts: pkt.PTS, key: pkt.KeyFrame, ctsoff: off}
		switch {
		case f.key && k0 == nil:
			k0 = f
		case f.key && k0 != nil && k1 == nil:
			k1 = f
			break collect
		case !f.key && k0 != nil && k1 == nil && mid == nil:
			mid = f
		}
		read++
		if read > 2000 {
			break
		}
	}
	dem.Close()

	if k0 == nil || k1 == nil {
		t.Fatalf("need at least two keyframes, got k0=%v k1=%v", k0 != nil, k1 != nil)
	}
	t.Logf("sample tb=%d/%d", tbNum, tbDen)
	if haveOff {
		t.Logf("ctsOffset(pts-dts) range=%d..%d sec=%.3f..%.3f",
			offMin, offMax, axisSec(offMin, tbNum, tbDen), axisSec(offMax, tbNum, tbDen))
	}
	t.Logf("K0 dts=%d pts=%d ctsoff=%d dtsSec=%.3f ptsSec=%.3f", k0.dts, k0.pts, k0.ctsoff,
		axisSec(k0.dts, tbNum, tbDen), axisSec(k0.pts, tbNum, tbDen))
	t.Logf("K1 dts=%d pts=%d ctsoff=%d dtsSec=%.3f ptsSec=%.3f", k1.dts, k1.pts, k1.ctsoff,
		axisSec(k1.dts, tbNum, tbDen), axisSec(k1.pts, tbNum, tbDen))
	if mid != nil {
		t.Logf("M  dts=%d pts=%d ctsoff=%d dtsSec=%.3f ptsSec=%.3f", mid.dts, mid.pts, mid.ctsoff,
			axisSec(mid.dts, tbNum, tbDen), axisSec(mid.pts, tbNum, tbDen))
	}

	// 微秒换算（-1 路径，AV_TIME_BASE）：秒 = 整数*num/den；微秒 = 秒*1e6。
	us := func(v int64) int64 {
		sec := axisSec(v, tbNum, tbDen)
		return int64(sec * float64(binding.TimeBase))
	}

	// ---- 路径 A：指定视频流，流 time_base 整数刻度 ----
	t.Log("== path A: stream=vIdx, stream time_base integer ==")
	axisCase(t, dllDir, url, keyHex, "A DTS fwd     ", vIdx, k1.dts, 0)
	axisCase(t, dllDir, url, keyHex, "A DTS backward", vIdx, k1.dts, binding.SeekBackward)
	axisCase(t, dllDir, url, keyHex, "A PTS fwd     ", vIdx, k1.pts, 0)
	axisCase(t, dllDir, url, keyHex, "A PTS backward", vIdx, k1.pts, binding.SeekBackward)

	// ---- 路径 B：stream=-1，AV_TIME_BASE 微秒（mpv 路径） ----
	t.Log("== path B: stream=-1, AV_TIME_BASE microseconds ==")
	axisCase(t, dllDir, url, keyHex, "B PTS us fwd     ", -1, us(k1.pts), 0)
	axisCase(t, dllDir, url, keyHex, "B PTS us backward", -1, us(k1.pts), binding.SeekBackward)
	axisCase(t, dllDir, url, keyHex, "B DTS us fwd     ", -1, us(k1.dts), 0)
	axisCase(t, dllDir, url, keyHex, "B DTS us backward", -1, us(k1.dts), binding.SeekBackward)

	// ---- 中间非关键帧方向核对：PTS BACKWARD 应落 K0，PTS 前向应落 K1 ----
	if mid != nil {
		t.Log("== mid-frame direction check (PTS) ==")
		axisCase(t, dllDir, url, keyHex, "M PTS backward", vIdx, mid.pts, binding.SeekBackward)
		axisCase(t, dllDir, url, keyHex, "M PTS fwd     ", vIdx, mid.pts, 0)
	}
}

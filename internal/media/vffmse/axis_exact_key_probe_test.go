//go:build windows

package vffmse

// 聚焦探针：续片锚点场景——下一片 seek 目标就是上一片 boundary 关键帧自己的
// PTS / DTS 原值（不是 near-start +512，也不是两 GOP 中点）。在真机 CENC 解封流上
// 核对：BACKWARD 喂关键帧原值时，PTS 轴是否落在该关键帧本身，DTS 轴是否错退上一 GOP。

import (
	"context"
	"errors"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
	"github.com/beilunyang/openhongguo/adapters"
	"github.com/beilunyang/openhongguo/sdk"
)

func TestSeekAxisExactKeyCenc(t *testing.T) {
	dllDir := dllDirOrSkip(t)

	epID := os.Getenv("VFFMSE_PROBE_EP")
	if epID == "" {
		epID = "7669645743384169496"
	}
	profile := os.Getenv("VFFMSE_PROBE_PROFILE")
	if profile == "" {
		profile = filepath.Join(os.Getenv("APPDATA"),
			"hong-guo-player-com.phoenix.read", "backend", "data", "anonymous.json")
	}
	if _, err := os.Stat(profile); err != nil {
		t.Skipf("profile missing: %v", err)
	}

	client, err := adapters.NewClient(profile, sdk.Options{
		RetryAttempts: 3,
		DeviceResets: sdk.Int(3),
		Logger:       log.Default(),
	})
	if err != nil {
		t.Skipf("new client: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pb, err := client.ResolvePlayback(ctx, epID, sdk.PlaybackOptions{})
	keyHex := ""
	if errors.Is(err, sdk.ErrDRMProtected) && pb != nil {
		if k, kerr := sdk.ContentKey(pb); kerr == nil {
			keyHex = k.Hex
		}
		err = nil
	}
	if err != nil {
		t.Skipf("resolve playback: %v", err)
	}
	if pb == nil || len(pb.Streams) == 0 {
		t.Skip("no playback streams")
	}

	var streamURL string
	for _, st := range pb.Streams {
		if st.Codec == "bytevc1" && st.URL != "" {
			streamURL = st.URL
			break
		}
	}
	if streamURL == "" {
		for _, st := range pb.Streams {
			if st.URL != "" {
				streamURL = st.URL
				break
			}
		}
	}
	if streamURL == "" {
		t.Skip("no usable stream URL")
	}
	t.Logf("episode=%s protected=%v streams=%d keyLen=%d", epID, pb.Protected, len(pb.Streams), len(keyHex))

	dem, err := binding.OpenDemuxer(dllDir, streamURL, binding.OpenConfig{KeyHex: keyHex})
	if err != nil {
		t.Fatalf("open cenc stream: %v", err)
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
		if len(keys) >= 6 {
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

	run := func(label string, stream int, ts int64, flags int) {
		d, err := binding.OpenDemuxer(dllDir, streamURL, binding.OpenConfig{KeyHex: keyHex})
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

	// roundtrip：模拟 HTTP 边界「刻度→秒(截断 places 位)→再乘回流刻度取整」的往返损失。
	roundTick := func(pts int64, places int64) int64 {
		sec := axisSec(pts, tbNum, tbDen)
		factor := math.Pow10(int(places))
		sec = math.Floor(sec*factor) / factor
		return int64(sec * float64(tbDen) / float64(tbNum))
	}

	// 原值：恰好等于关键帧的 pts / dts。
	for _, ki := range []int{1, 2} {
		k := keys[ki]
		t.Logf("== exact KEY[%d]: pts=%d (%.3fs) dts=%d (%.3fs) ==",
			ki, k.pts, axisSec(k.pts, tbNum, tbDen), k.dts, axisSec(k.dts, tbNum, tbDen))
		run("A PTS BACKWARD", vIdx, k.pts, binding.SeekBackward)
		run("A DTS BACKWARD", vIdx, k.dts, binding.SeekBackward)
		run("B PTS us BACK ", -1, us(k.pts), binding.SeekBackward)
		run("B DTS us BACK ", -1, us(k.dts), binding.SeekBackward)
		// 秒往返：f=3（现行 header 精度）与 f=6 对照。
		run("A rt3 BACKWARD", vIdx, roundTick(k.pts, 3), binding.SeekBackward)
		run("A rt6 BACKWARD", vIdx, roundTick(k.pts, 6), binding.SeekBackward)
		t.Logf("   roundtick f3=%d f6=%d (orig pts=%d)", roundTick(k.pts, 3), roundTick(k.pts, 6), k.pts)
	}
}

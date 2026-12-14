//go:build windows

package vffmse

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
	"github.com/beilunyang/openhongguo/adapters"
	"github.com/beilunyang/openhongguo/sdk"
)

// TestSeekAxisCencRemote 加密 CENC-AES-CTR 解封流的 seek 轴边界对照。
//
// 与本地/合成片探针同套目标构造：中点目标两轴应同 GOP；紧贴 GOP 起点的边界目标，
// 喂 PTS + BACKWARD 落当前 GOP，误喂 DTS 被二次折减回退上一 GOP。本探针核对库内
// 解密是否改变这一时间轴行为（解密只解负载，不动 DTS/PTS 折算）。
//
// 取数：匿名档案现 ResolvePlayback，受保护分集取 ContentKey，选 bytevc1（HEVC 1080p）。
// 票据 25 分钟过期，探针内现取现用；无档案/网络/流时 skip。
func TestSeekAxisCencRemote(t *testing.T) {
	dllDir := dllDirOrSkip(t)

	epID := os.Getenv("VFFMSE_PROBE_EP")
	if epID == "" {
		epID = "7669645733426908184"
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
		DeviceResets:  sdk.Int(3),
		Logger:        log.Default(),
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
		if len(keys) >= 12 {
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
	goals := []struct {
		name     string
		pts, dts int64
	}{
		{"K1/K2 mid", (keys[1].pts + keys[2].pts) / 2, (keys[1].dts + keys[2].dts) / 2},
		{"K1 near", keys[1].pts + frame, keys[1].dts + frame},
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
	for _, g := range goals {
		t.Logf("== goal %s: pts=%d (%.3fs) dts=%d (%.3fs) ==",
			g.name, g.pts, axisSec(g.pts, tbNum, tbDen),
			g.dts, axisSec(g.dts, tbNum, tbDen))
		run("A PTS BACKWARD", vIdx, g.pts, binding.SeekBackward)
		run("A DTS BACKWARD", vIdx, g.dts, binding.SeekBackward)
		run("B PTS us BACK ", -1, us(g.pts), binding.SeekBackward)
		run("B DTS us BACK ", -1, us(g.dts), binding.SeekBackward)
	}
}

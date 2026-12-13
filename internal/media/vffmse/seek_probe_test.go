//go:build windows

package vffmse

import (
	"io"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// TestSeekLandsOnKeyframeLocal 探针：对若干目标秒新开会话走 SeekSeconds（BACKWARD
// 时间戳 seek，对齐 mpv demux_seek_lavf），读回首个视频包，记录落点 DTS/PTS/关键帧，
// 核对 seek 不致命且落点包可读。无段表对照，落点关键帧属性由库决定。
func TestSeekLandsOnKeyframeLocal(t *testing.T) {
	dllDir := dllDirOrSkip(t)
	mp4 := findLocalMP4(t)
	if mp4 == "" {
		t.Skip("no local mp4 sample")
	}

	targets := []float64{0, 10, 25}
	for _, sec := range targets {
		dem, err := binding.OpenDemuxer(dllDir, mp4, binding.OpenConfig{})
		if err != nil {
			t.Fatalf("open sec=%.2f: %v", sec, err)
		}
		vIdx, err := dem.VideoStreamIndex()
		if err != nil {
			t.Fatalf("vIdx sec=%.2f: %v", sec, err)
		}
		seekErr := dem.SeekSeconds(sec)
		landed := false
		for {
			pkt, err := dem.ReadPacket()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("read sec=%.2f: %v", sec, err)
			}
			if pkt.StreamIndex == vIdx {
				t.Logf("sec=%.2f landedDTS=%d landedPTS=%d key=%v seekErr=%v",
					sec, pkt.DTS, pkt.PTS, pkt.KeyFrame, seekErr)
				landed = true
				break
			}
		}
		if !landed {
			t.Errorf("sec=%.2f: no video packet after seek", sec)
		}
		dem.Close()
	}
}

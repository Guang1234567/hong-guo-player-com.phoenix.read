package vffmse

import (
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// buildTestTrack 造一条 timescale=30000、每秒一个 GOP（30 帧）的视频轨；sync 落在 0/30/60。
func buildTestTrack() *mp4box.ParsedTrack {
	const ts = 30000
	samples := make([]mp4box.Mp4Sample, 61)
	for i := range samples {
		samples[i].Index = i
		samples[i].Dts = uint64(i) * 1000
		samples[i].Duration = 1000
		samples[i].IsSync = i%30 == 0
	}
	return &mp4box.ParsedTrack{Timescale: ts, Samples: samples}
}

func TestLocateKeyFrameBackward(t *testing.T) {
	m := &mp4box.ParsedMp4{VideoTrack: buildTestTrack()}

	cases := []struct {
		name      string
		targetSec float64
		wantHit   int
		wantNext  int // -1 表示 nil
	}{
		{"帧内前段落首 GOP", 0.5, 0, 30},
		{"帧内中段落第二 GOP", 1.5, 30, 60},
		{"超过尾 GOP 落点尾关键帧", 2.5, 60, -1},
		{"0 秒落点首关键帧", 0.0, 0, 30},
		{"负秒兜底首帧", -1.0, 0, 30},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hit, next, ok := locateKeyFrame(m, c.targetSec)
			if !ok {
				t.Fatal("locateKeyFrame returned ok=false")
			}
			if hit.sampleIndex != c.wantHit {
				t.Errorf("hit=%d want %d", hit.sampleIndex, c.wantHit)
			}
			if c.wantNext < 0 {
				if next != nil {
					t.Errorf("next=%d want nil", next.sampleIndex)
				}
			} else if next == nil || next.sampleIndex != c.wantNext {
				t.Errorf("next=%v want %d", next, c.wantNext)
			}
		})
	}
}

func TestLocateKeyFrameUnavailable(t *testing.T) {
	if _, _, ok := locateKeyFrame(nil, 1.0); ok {
		t.Error("nil table should report unavailable")
	}
	m := &mp4box.ParsedMp4{}
	if _, _, ok := locateKeyFrame(m, 1.0); ok {
		t.Error("no video track should report unavailable")
	}
}

func TestAnchorAxes(t *testing.T) {
	ts := uint32(30000)
	s := mp4box.Mp4Sample{Dts: 30000, CtsOffset: 1000}
	if got := sampleDtsSec(s, ts); got != 1.0 {
		t.Errorf("dtsSec=%v want 1.0", got)
	}
	if got := samplePtsSec(s, ts); got != 31000/30000.0 {
		t.Errorf("ptsSec=%v want %v", got, 31000/30000.0)
	}
}

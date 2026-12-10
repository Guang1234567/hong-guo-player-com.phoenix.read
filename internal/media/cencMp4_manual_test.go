package media

import (
	"os"
	"testing"
)

func TestManualParseMoov(t *testing.T) {
	path := os.Getenv("MP4_TEST_FILE")
	if path == "" {
		t.Skip("MP4_TEST_FILE not set")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ParseMoov(b)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("duration=%.2f videoSamples=%d audioSamples=%d segments=%d",
		m.DurationSec, len(m.VideoTrack.Samples), len(m.AudioTrack.Samples), len(m.Segments))

	buildTrack := func(track *ParsedTrack, audio bool, out string) {
		if out == "" {
			return
		}
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		var all []byte
		all = append(all, track.BuildInitSegment()...)
		for i, seg := range m.Segments {
			payloads, samples, err := readSegmentPayloads(f, track, seg, audio)
			if err != nil {
				t.Fatal(err)
			}
			if len(samples) == 0 {
				continue
			}
			all = append(all, BuildMediaSegment(track.ID, uint32(i+1), samples, payloads)...)
		}
		if err := os.WriteFile(out, all, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s -> %s (%d bytes)", track.Type, out, len(all))
	}
	buildTrack(m.VideoTrack, false, os.Getenv("MP4_OUT_VIDEO"))
	if m.AudioTrack != nil {
		buildTrack(m.AudioTrack, true, os.Getenv("MP4_OUT_AUDIO"))
	}
}

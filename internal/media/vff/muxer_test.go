package vff

import (
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

func TestNormalizeTimestampsFirstPacketZeroed(t *testing.T) {
	m := &Muxer{baseTs: []int64{-1}}
	p := &binding.AvPacket{PTS: 2020, DTS: 2000}

	m.normalizeTimestamps(p, 0)
	if m.baseTs[0] != 2000 {
		t.Fatalf("base = %d, want 2000", m.baseTs[0])
	}
	if p.DTS != 0 || p.PTS != 20 {
		t.Fatalf("first packet dts=%d pts=%d, want 0 / 20", p.DTS, p.PTS)
	}
}

func TestNormalizeTimestampsSubsequentPacketShifted(t *testing.T) {
	m := &Muxer{baseTs: []int64{2000}}
	p := &binding.AvPacket{PTS: 2110, DTS: 2100}

	m.normalizeTimestamps(p, 0)
	if p.DTS != 100 || p.PTS != 110 {
		t.Fatalf("dts=%d pts=%d, want 100 / 110", p.DTS, p.PTS)
	}
}

func TestNormalizeTimestampsBaseFallsBackToPTS(t *testing.T) {
	m := &Muxer{baseTs: []int64{-1}}
	// dts 缺失（NOPTS），基准退回 pts。
	p := &binding.AvPacket{PTS: 1500, DTS: binding.NoptsValue}

	m.normalizeTimestamps(p, 0)
	if m.baseTs[0] != 1500 {
		t.Fatalf("base = %d, want 1500", m.baseTs[0])
	}
	if p.PTS != 0 {
		t.Fatalf("pts=%d, want 0", p.PTS)
	}
	if p.DTS != binding.NoptsValue {
		t.Fatalf("dts should stay NOPTS, got %d", p.DTS)
	}
}

func TestNormalizeTimestampsNoptsUntouched(t *testing.T) {
	m := &Muxer{baseTs: []int64{2000}}
	p := &binding.AvPacket{PTS: binding.NoptsValue, DTS: binding.NoptsValue}

	m.normalizeTimestamps(p, 0)
	if p.PTS != binding.NoptsValue || p.DTS != binding.NoptsValue {
		t.Fatal("NOPTS packet must not be shifted")
	}
}

func TestNormalizeTimestampsOutOfRangeNoop(t *testing.T) {
	m := &Muxer{baseTs: []int64{-1}}
	p := &binding.AvPacket{PTS: 500, DTS: 400}

	m.normalizeTimestamps(p, 3) // 越界轨号
	if m.baseTs[0] != -1 || p.DTS != 400 || p.PTS != 500 {
		t.Fatal("out-of-range track must be a no-op")
	}
}

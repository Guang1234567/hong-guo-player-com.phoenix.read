package vff

import "testing"

func TestNormalizeTimestampsFirstPacketZeroed(t *testing.T) {
	m := &Muxer{baseTs: []int64{-1}}
	p := &avPacket{pts: 2020, dts: 2000}

	m.normalizeTimestamps(p, 0)
	if m.baseTs[0] != 2000 {
		t.Fatalf("base = %d, want 2000", m.baseTs[0])
	}
	if p.dts != 0 || p.pts != 20 {
		t.Fatalf("first packet dts=%d pts=%d, want 0 / 20", p.dts, p.pts)
	}
}

func TestNormalizeTimestampsSubsequentPacketShifted(t *testing.T) {
	m := &Muxer{baseTs: []int64{2000}}
	p := &avPacket{pts: 2110, dts: 2100}

	m.normalizeTimestamps(p, 0)
	if p.dts != 100 || p.pts != 110 {
		t.Fatalf("dts=%d pts=%d, want 100 / 110", p.dts, p.pts)
	}
}

func TestNormalizeTimestampsBaseFallsBackToPTS(t *testing.T) {
	m := &Muxer{baseTs: []int64{-1}}
	// dts 缺失（NOPTS），基准退回 pts。
	p := &avPacket{pts: 1500, dts: avNoptsValue}

	m.normalizeTimestamps(p, 0)
	if m.baseTs[0] != 1500 {
		t.Fatalf("base = %d, want 1500", m.baseTs[0])
	}
	if p.pts != 0 {
		t.Fatalf("pts=%d, want 0", p.pts)
	}
	if p.dts != avNoptsValue {
		t.Fatalf("dts should stay NOPTS, got %d", p.dts)
	}
}

func TestNormalizeTimestampsNoptsUntouched(t *testing.T) {
	m := &Muxer{baseTs: []int64{2000}}
	p := &avPacket{pts: avNoptsValue, dts: avNoptsValue}

	m.normalizeTimestamps(p, 0)
	if p.pts != avNoptsValue || p.dts != avNoptsValue {
		t.Fatal("NOPTS packet must not be shifted")
	}
}

func TestNormalizeTimestampsOutOfRangeNoop(t *testing.T) {
	m := &Muxer{baseTs: []int64{-1}}
	p := &avPacket{pts: 500, dts: 400}

	m.normalizeTimestamps(p, 3) // 越界轨号
	if m.baseTs[0] != -1 || p.dts != 400 || p.pts != 500 {
		t.Fatal("out-of-range track must be a no-op")
	}
}

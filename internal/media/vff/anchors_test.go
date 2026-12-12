package vff

import "testing"

func TestAnchorTableLookup(t *testing.T) {
	tbl := newAnchorTable()

	// 空表：无锚点。
	if got := tbl.lookup(100); got != -1 {
		t.Fatalf("empty table lookup = %d, want -1", got)
	}

	// srcPos<0（源位置未知）不入表。
	tbl.record(anchor{outOffset: 0, srcPos: -1, streamIdx: 0})
	if tbl.len() != 0 {
		t.Fatal("packet with unknown srcPos must not be recorded")
	}

	entries := []anchor{
		{outOffset: 0, srcPos: 1000, streamIdx: 0},
		{outOffset: 2000, srcPos: 3000, streamIdx: 0},
		{outOffset: 5000, srcPos: 7000, streamIdx: 0},
	}
	for _, e := range entries {
		tbl.record(e)
	}

	cases := []struct {
		offset int64
		want   int64
	}{
		{-1, -1},      // 小于第一条锚点
		{0, 1000},     // 正好落在第一条
		{1999, 1000},  // 第一条区间内
		{2000, 3000},  // 正好落在第二条
		{4999, 3000},  // 第二条区间内
		{5000, 7000},  // 正好落在第三条
		{99999, 7000}, // 超出最后一条，取最后一条
	}
	for _, c := range cases {
		if got := tbl.lookup(c.offset); got != c.want {
			t.Errorf("lookup(%d) = %d, want %d", c.offset, got, c.want)
		}
	}
}

func TestAnchorTableNilSafe(t *testing.T) {
	var tbl *anchorTable
	tbl.record(anchor{srcPos: 5}) // 不应 panic
	if got := tbl.lookup(10); got != -1 {
		t.Errorf("nil table lookup = %d, want -1", got)
	}
	if tbl.len() != 0 {
		t.Errorf("nil table len = %d, want 0", tbl.len())
	}
}

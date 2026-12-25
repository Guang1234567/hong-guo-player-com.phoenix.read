package vffgo

import "testing"

func TestZZParseByteRange(t *testing.T) {
	const total uint64 = 1000
	cases := []struct {
		header string
		valid  bool
		bad    bool
		open   bool
		lo, hi uint64
	}{
		{"", false, false, false, 0, total - 1},          // 全量
		{"bytes=0-", true, false, true, 0, total - 1},    // 开区间
		{"bytes=100-199", true, false, false, 100, 199},  // 闭区间
		{"bytes=500-", true, false, true, 500, 999},      // 开区间到末尾
		{"bytes=-200", true, false, false, 800, 999},     // 后缀
		{"bytes=900-1200", true, false, false, 900, 999}, // 右端越界截断
		{"bytes=1000-", false, true, false, 0, 0},        // 起始越界
		{"bytes=200-100", false, true, false, 0, 0},      // 反向区间
		{"bytes=abc-10", false, true, false, 0, 0},       // 非法数字
		{"items=0-10", false, true, false, 0, 0},         // 非 bytes 单位
	}
	for _, c := range cases {
		r := parseByteRange(c.header, total)
		if r.bad != c.bad {
			t.Errorf("%q: bad=%v want %v", c.header, r.bad, c.bad)
			continue
		}
		if c.bad {
			continue
		}
		if r.valid != c.valid || r.lo != c.lo || r.hi != c.hi {
			t.Errorf("%q: got [%d,%d] valid=%v want [%d,%d] valid=%v", c.header, r.lo, r.hi, r.valid, c.lo, c.hi, c.valid)
		}
		if r.open != c.open {
			t.Errorf("%q: open=%v want %v", c.header, r.open, c.open)
		}
	}
}

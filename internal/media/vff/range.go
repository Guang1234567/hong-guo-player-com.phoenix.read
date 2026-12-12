package vff

import (
	"errors"
	"strconv"
	"strings"
)

// ErrRangeUnsatisfiable 请求区间越界（HTTP 416）。
var ErrRangeUnsatisfiable = errors.New("requested range unsatisfiable")

// byteRange 解析后的字节区间。valid=false 表示客户端未带 Range（返回全量 200）。
// open=true 表示开放区间（bytes=L-），结束到文件尾，走流式分批回吐。
type byteRange struct {
	lo    uint64
	hi    uint64
	valid bool
	bad   bool
	open  bool
}

// parseByteRange 解析 HTTP `Range: bytes=...` 头。
// 支持闭区间 `bytes=L-R`、开区间 `bytes=L-`、后缀 `bytes=-N`；空头表示全量。
// total 为已知总长度（0 表示长度未知，开放区间不做上界校验）。
func parseByteRange(header string, total uint64) byteRange {
	header = strings.TrimSpace(header)
	if header == "" {
		return byteRange{lo: 0, hi: total - 1, valid: false}
	}
	if !strings.HasPrefix(strings.ToLower(header), "bytes=") {
		return byteRange{bad: true}
	}
	spec := strings.TrimSpace(header[len("bytes="):])
	dash := strings.Index(spec, "-")
	if dash < 0 {
		return byteRange{bad: true}
	}
	left := strings.TrimSpace(spec[:dash])
	right := strings.TrimSpace(spec[dash+1:])

	var lo, hi uint64
	var open bool
	switch {
	case left == "" && right == "":
		return byteRange{bad: true}
	case left == "":
		// 后缀：取最后 N 字节。
		n, err := strconv.ParseUint(right, 10, 64)
		if err != nil || n == 0 {
			return byteRange{bad: true}
		}
		if total == 0 || n >= total {
			lo, hi = 0, total-1
		} else {
			lo, hi = total-n, total-1
		}
	case right == "":
		// 开区间：从 L 到文件末尾。
		l, err := strconv.ParseUint(left, 10, 64)
		if err != nil {
			return byteRange{bad: true}
		}
		lo, hi = l, total-1
		open = true
	default:
		l, errL := strconv.ParseUint(left, 10, 64)
		r, errR := strconv.ParseUint(right, 10, 64)
		if errL != nil || errR != nil {
			return byteRange{bad: true}
		}
		lo, hi = l, r
	}

	if total > 0 {
		if lo > hi || lo >= total {
			return byteRange{bad: true}
		}
		if hi >= total {
			hi = total - 1
		}
	}
	return byteRange{lo: lo, hi: hi, valid: true, open: open}
}

package media

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"strings"
)

// ErrRangeUnsatisfiable 请求区间越界（HTTP 416）。
var ErrRangeUnsatisfiable = errors.New("requested range unsatisfiable")

// byteRange 解析后的字节区间。valid=false 表示客户端未带 Range（返回全量 200）。
type byteRange struct {
	lo    uint64
	hi    uint64
	valid bool
	bad   bool
}

// parseByteRange 解析 HTTP `Range: bytes=...` 头。
// 支持闭区间 `bytes=L-R`、开区间 `bytes=L-`、后缀 `bytes=-N`；空头表示全量。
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
	switch {
	case left == "" && right == "":
		return byteRange{bad: true}
	case left == "":
		// 后缀：取最后 N 字节。
		n, err := strconv.ParseUint(right, 10, 64)
		if err != nil || n == 0 {
			return byteRange{bad: true}
		}
		if n >= total {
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
	default:
		l, errL := strconv.ParseUint(left, 10, 64)
		r, errR := strconv.ParseUint(right, 10, 64)
		if errL != nil || errR != nil {
			return byteRange{bad: true}
		}
		lo, hi = l, r
	}

	if lo > hi || lo >= total {
		return byteRange{bad: true}
	}
	if hi >= total {
		hi = total - 1
	}
	return byteRange{lo: lo, hi: hi, valid: true}
}

// readRange 取出虚拟文件 [lo, hi] 闭区间的明文字节。静态段（ftyp/moov/mdat 头）
// 直接切片；mdat payload 段按样本定位，经缓存层取明文后裁剪拼接。
func (se *vmp4Session) readRange(ctx context.Context, svc *Service, lo, hi uint64) ([]byte, error) {
	total := se.TotalBytes()
	if lo >= total {
		return nil, ErrRangeUnsatisfiable
	}
	if hi >= total {
		hi = total - 1
	}

	var buf bytes.Buffer
	copySeg(&buf, se.ftyp, 0, lo, hi)
	copySeg(&buf, se.moov, uint64(len(se.ftyp)), lo, hi)
	copySeg(&buf, se.mdatHdr, se.MoovEnd(), lo, hi)

	payBase := se.PayloadBase()
	if hi >= payBase && lo < total {
		idx := se.layout.SamplesInRange(lo, hi+1)
		if len(idx) > 0 {
			vsList := make([]VirtualSample, len(idx))
			for k, i := range idx {
				vsList[k] = se.layout.Samples[i]
			}
			plains, err := svc.vmp4SamplesPlain(ctx, se.entry, vsList)
			if err != nil {
				return nil, err
			}
			for k, i := range idx {
				vs := &se.layout.Samples[i]
				sLo := max(lo, vs.VirtOffset)
				sHi := min(hi, vs.VirtOffset+uint64(vs.Size)-1)
				if sLo > sHi {
					continue
				}
				plain := plains[k]
				off := sLo - vs.VirtOffset
				buf.Write(plain[off : off+(sHi-sLo+1)])
			}
		}
	}
	return buf.Bytes(), nil
}

// copySeg 把静态段 data（起始偏移 base）与请求区间 [rLo, rHi] 的交集写入 buf。
func copySeg(buf *bytes.Buffer, data []byte, base, rLo, rHi uint64) {
	dLo := max(rLo, base)
	dHi := min(rHi, base+uint64(len(data))-1)
	if dLo > dHi {
		return
	}
	buf.Write(data[dLo-base : dHi-base+1])
}

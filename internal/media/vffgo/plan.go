package vffgo

import (
	"bytes"
	"context"
	"crypto/cipher"
	"io"
	"net/http"
	"sort"
	"sync/atomic"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// cencProbeSize 开局回源的头部前缀大小：覆盖 typical ftyp+moov（+ 少量开头 mdat），
// 一次 RTT 拿到样本表与补丁定位所需的原始头部字节。
const cencProbeSize = 512 << 10

// vffgoStreamBlock 在线开放区间流式回源的固定块大小：边读边解边吐，首帧只等一块到位，
// 不在内存囤整集密文。
const vffgoStreamBlock = 512 << 10

// piffSencUUID PIFF SampleEncryptionBox UUID：a2394f52-5a9b-4f14-a244-6c427c648df4。
var piffSencUUID = [16]byte{
	0xa2, 0x39, 0x4f, 0x52, 0x5a, 0x9b, 0x4f, 0x14,
	0xa2, 0x44, 0x6c, 0x42, 0x7c, 0x64, 0x8d, 0xf4,
}

// cencPlan 一条流的原样代理计划：头部补丁、加密区间表、AES block 与头部前缀缓存。
// 外壳（盒边界/偏移/间隙/总长度）原样保留，对外偏移即上游偏移；响应时按 patches 等长
// 原地覆写、按 spans 区间就地 CTR 解密，clear 段与盒间隙原样透传。
type cencPlan struct {
	source Source

	totalSize int64
	block     cipher.Block
	spans     []cencSpan
	patches   []bytePatch

	// head 开局回源的原始头部前缀（ftyp+moov 及截断的开头 mdat），头部区间直供用。
	head []byte
	// lastUsed 最近取用的 unix 秒戳，供空闲 TTL 淘汰。
	lastUsed atomic.Int64
}

// newCencPlan 经 Backend 取样本表与头部前缀，派生补丁与加密区间表，装配原样代理计划。
func newCencPlan(ctx context.Context, m *Manager, src Source) (*cencPlan, error) {
	parsed, err := m.backend.ParsedMoov(ctx, src)
	if err != nil {
		return nil, err
	}
	head, base, total, err := m.backend.FetchSource(ctx, src, 0, cencProbeSize-1)
	if err != nil {
		return nil, err
	}
	if base < 0 {
		base = 0
	}

	dec, err := m.backend.Decryptor(src.KeyHex)
	if err != nil {
		return nil, err
	}

	p := &cencPlan{
		source:    src,
		totalSize: total,
		head:      head,
		patches:   derivePatches(head),
		spans:     deriveSpans(parsed),
	}
	if dec != nil {
		p.block = dec.Block()
	}
	p.touch()
	return p, nil
}

func (p *cencPlan) touch() { p.lastUsed.Store(time.Now().Unix()) }

// totalBytes 对外可见文件总字节数（上游原样长度，未重排）。
func (p *cencPlan) totalBytes() uint64 { return uint64(p.totalSize) }

// transform 在 buf（代表 [fileOffset, fileOffset+len(buf))）上先打头部补丁、再按 span 就地解密。
// clear 段、盒间隙与非加密字节原样透传。
func (p *cencPlan) transform(buf []byte, fileOffset uint64) {
	applyBytePatches(buf, fileOffset, p.patches)
	decryptCENCSpans(p.block, buf, fileOffset, p.spans)
}

// serveRange 混合拼装并回吐闭区间 [lo, hi] 明文：头部内存前缀优先，其次缓存连续前缀，
// 空洞按 nextHoleEnd 定界后回源落缓存再变换。flush 非空时每段写后刷新，供开放/全量流式。
func (p *cencPlan) serveRange(ctx context.Context, m *Manager, lo, hi uint64, w io.Writer, flush http.Flusher) error {
	prefix := flowPrefix(p.source)
	pos := lo
	headLen := uint64(len(p.head))

	// 首段写出打点：整条请求第一次把字节写回播放器的时机（日志时间戳与 header sent 对账）。
	first := true
	reportFirst := func(offset uint64, n int) {
		if first {
			first = false
			m.backend.Logf("vffgo first-write episode=%s offset=%d bytes=%d", p.source.EpisodeID, offset, n)
		}
	}

	for pos <= hi {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		// 1. 开局已回源的头部前缀（ftyp+moov+少量开头 mdat），内存直供。
		if pos < headLen {
			end := min(hi, headLen-1)
			data := make([]byte, end-pos+1)
			copy(data, p.head[pos:end+1])
			p.transform(data, pos)
			if _, err := w.Write(data); err != nil {
				return err
			}
			reportFirst(pos, len(data))
			if flush != nil {
				flush.Flush()
			}
			pos = end + 1
			continue
		}

		// 2. 缓存连续前缀。
		if cached := m.cache.readPrefix(prefix, int64(pos), int64(hi-pos+1)); len(cached) > 0 {
			p.transform(cached, pos)
			if _, err := w.Write(cached); err != nil {
				return err
			}
			reportFirst(pos, len(cached))
			pos += uint64(len(cached))
			continue
		}

		// 3. 空洞：向后定界到下一段已缓存起点之前，流式回源，按固定块边解边吐并回填缓存，
		// 首帧只等一块到位，不在内存囤整集密文。
		holeEnd := uint64(m.cache.nextHoleEnd(prefix, int64(pos), int64(hi)))
		rc, base, err := m.backend.FetchStream(ctx, p.source, int64(pos), int64(holeEnd))
		if err != nil {
			return err
		}
		streamPos := max(pos, uint64(base))
		buf := make([]byte, vffgoStreamBlock)
		for {
			n, readErr := rc.Read(buf)
			if n > 0 {
				chunk := buf[:n]
				m.cache.PutCipher(prefix, int64(streamPos), chunk)
				p.transform(chunk, streamPos)
				if _, err := w.Write(chunk); err != nil {
					_ = rc.Close()
					return err
				}
				reportFirst(streamPos, n)
				if flush != nil {
					flush.Flush()
				}
				streamPos += uint64(n)
			}
			if readErr != nil {
				break
			}
		}
		_ = rc.Close()
		pos = streamPos
	}
	return nil
}

// readRange 取闭区间 [lo, hi] 明文一次性回写（闭合 Range 小批量用）。
func (p *cencPlan) readRange(ctx context.Context, m *Manager, lo, hi uint64) ([]byte, error) {
	total := p.totalBytes()
	if lo >= total {
		return nil, ErrRangeUnsatisfiable
	}
	if hi >= total {
		hi = total - 1
	}
	var buf bytes.Buffer
	if err := p.serveRange(ctx, m, lo, hi, &buf, nil); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// deriveSpans 从已解析双轨样本表派生加密区间表；整样本/子样本分段口径见 appendSpansFromSample。
// spans 按文件起始偏移升序，解密二分定位。
func deriveSpans(parsed *mp4box.ParsedMp4) []cencSpan {
	var spans []cencSpan
	if parsed == nil {
		return spans
	}
	for _, tr := range []*mp4box.ParsedTrack{parsed.VideoTrack, parsed.AudioTrack} {
		if tr == nil {
			continue
		}
		for i := range tr.Samples {
			spans = appendSpansFromSample(spans, tr.Samples[i])
		}
	}
	sort.Slice(spans, func(a, b int) bool { return spans[a].fileStart < spans[b].fileStart })
	return spans
}

// derivePatches 在原始头部字节上轻量遍历盒树，生成等长原地补丁：
//   - stsd entry 的 encv/enca 四字节按 frma origFmt 回写 avc1/hvc1/mp4a；
//   - sinf / senc / saiz / saio / pssh（含 PIFF uuid senc）原地类型改 free、载荷清零。
//
// 只记录盒在原始字节上的绝对偏移，不重解析载荷、不改文件长度。
func derivePatches(head []byte) []bytePatch {
	var patches []bytePatch
	if len(head) == 0 {
		return patches
	}
	moovs := findTopBoxes(head, fourCC("moov"))
	if len(moovs) == 0 {
		return patches
	}
	moov := moovs[0]
	moovChildren := parseChildBoxes(head, moov)
	for i := range moovChildren {
		b := moovChildren[i]
		switch b.typ {
		case fourCC("pssh"):
			patches = append(patches, makeFreePatches(b)...)
		case fourCC("trak"):
			patches = append(patches, deriveTrakPatches(head, b)...)
		}
	}
	sort.Slice(patches, func(a, b int) bool { return patches[a].offset < patches[b].offset })
	return patches
}

func deriveTrakPatches(head []byte, trak mp4Box) []bytePatch {
	var patches []bytePatch
	children := parseChildBoxes(head, trak)
	var mdia mp4Box
	for i := range children {
		b := children[i]
		switch b.typ {
		case fourCC("mdia"):
			mdia = b
		case fourCC("senc"):
			patches = append(patches, makeFreePatches(b)...)
		case fourCC("uuid"):
			if b.uuid == piffSencUUID {
				patches = append(patches, makeFreePatches(b)...)
			}
		case fourCC("saiz"), fourCC("saio"):
			if isCENCAuxBox(b.payload(head, 0)) {
				patches = append(patches, makeFreePatches(b)...)
			}
		}
	}
	if mdia.typ != fourCC("mdia") {
		return patches
	}
	mdiaChildren := parseChildBoxes(head, mdia)
	var minf mp4Box
	for i := range mdiaChildren {
		if mdiaChildren[i].typ == fourCC("minf") {
			minf = mdiaChildren[i]
			break
		}
	}
	if minf.typ != fourCC("minf") {
		return patches
	}
	minfChildren := parseChildBoxes(head, minf)
	var stbl mp4Box
	for i := range minfChildren {
		if minfChildren[i].typ == fourCC("stbl") {
			stbl = minfChildren[i]
			break
		}
	}
	if stbl.typ != fourCC("stbl") {
		return patches
	}
	stblChildren := parseChildBoxes(head, stbl)
	var stsd mp4Box
	for i := range stblChildren {
		b := stblChildren[i]
		switch b.typ {
		case fourCC("stsd"):
			stsd = b
		case fourCC("senc"):
			patches = append(patches, makeFreePatches(b)...)
		case fourCC("uuid"):
			if b.uuid == piffSencUUID {
				patches = append(patches, makeFreePatches(b)...)
			}
		case fourCC("saiz"), fourCC("saio"):
			if isCENCAuxBox(b.payload(head, 0)) {
				patches = append(patches, makeFreePatches(b)...)
			}
		}
	}
	if stsd.typ == fourCC("stsd") {
		patches = append(patches, deriveStsdPatches(head, stsd)...)
	}
	return patches
}

func deriveStsdPatches(head []byte, stsd mp4Box) []bytePatch {
	var patches []bytePatch
	data := stsd.payload(head, 0)
	if len(data) < 8 {
		return patches
	}
	entryCount := uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7])
	entries, err := parseBoxes(data[8:], stsd.payloadOffset()+8)
	if err != nil {
		return patches
	}
	if uint32(len(entries)) < entryCount {
		entryCount = uint32(len(entries))
	}
	for i := uint32(0); i < entryCount; i++ {
		entry := entries[i]
		if entry.typ != fourCC("encv") && entry.typ != fourCC("enca") {
			continue
		}
		ePayload := entry.payload(head, 0)
		var childStart uint64
		if entry.typ == fourCC("encv") {
			childStart = 78
		} else {
			if len(ePayload) < 28 {
				continue
			}
			audioVer := uint16(ePayload[8])<<8 | uint16(ePayload[9])
			switch audioVer {
			case 1:
				childStart = 44
			case 2:
				childStart = 64
			default:
				childStart = 28
			}
		}
		if uint64(len(ePayload)) < childStart {
			continue
		}
		children, err := parseBoxes(ePayload[childStart:], entry.payloadOffset()+childStart)
		if err != nil {
			continue
		}
		var sinf mp4Box
		for j := range children {
			if children[j].typ == fourCC("sinf") {
				sinf = children[j]
				break
			}
		}
		if sinf.typ != fourCC("sinf") {
			continue
		}
		origFmt, ok := sinfOrigFmt(head, sinf)
		if !ok {
			continue
		}
		fmtCopy := make([]byte, 4)
		copy(fmtCopy, origFmt[:])
		patches = append(patches, bytePatch{offset: entry.offset + 4, data: fmtCopy})
		patches = append(patches, makeFreePatches(sinf)...)
	}
	return patches
}

// sinfOrigFmt 从 sinf/frma 取原始格式四字节（avc1/hvc1/mp4a/...）。
func sinfOrigFmt(head []byte, sinf mp4Box) ([4]byte, bool) {
	children := parseChildBoxes(head, sinf)
	for i := range children {
		if children[i].typ != fourCC("frma") {
			continue
		}
		data := children[i].payload(head, 0)
		if len(data) < 4 {
			return [4]byte{}, false
		}
		var orig [4]byte
		copy(orig[:], data[:4])
		return orig, true
	}
	return [4]byte{}, false
}

func findTopBoxes(buf []byte, typ [4]byte) []mp4Box {
	boxes, err := parseBoxes(buf, 0)
	if err != nil {
		return nil
	}
	var out []mp4Box
	for _, b := range boxes {
		if b.typ == typ {
			out = append(out, b)
		}
	}
	return out
}

// parseChildBoxes 解析父盒载荷内的同级子盒；父盒边界越界即返回已收集部分。
func parseChildBoxes(head []byte, parent mp4Box) []mp4Box {
	payload := parent.payload(head, 0)
	boxes, err := parseBoxes(payload, parent.payloadOffset())
	if err != nil {
		return nil
	}
	return boxes
}

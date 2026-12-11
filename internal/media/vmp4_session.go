package media

import (
	"bytes"
	"context"
	"net/http"
	"sync/atomic"
	"time"
)

// vmp4SessionTTL 虚拟 MP4 会话（moov + 布局）在内存中保留的最长空闲时间；
// 超时由 cleanupLoop 淘汰，避免长时间浏览多集后会话无限累积。
const vmp4SessionTTL = 30 * time.Minute

// vmp4FullBatchSamples 全量流式回吐时每批取/写的样本数；写一批刷新一批，
// 把单批内存压在有限范围，不在内存拼装整集明文。
const vmp4FullBatchSamples = 32

// 阶段 4：方案 B 虚拟 MP4 会话。绑定一条流已解析的样本表、布局与三段静态字节
// （ftyp / moov / mdat 盒头），mdat payload 的样本明文按需经阶段 3 缓存层取。
//
// 虚拟文件布局（与阶段 1 布局常量对齐）：
//
//	[0, ftypSize)            ftyp 盒
//	[ftypSize, moovEnd)      moov 盒（阶段 2 生成，stco 指向 VirtOffset）
//	[moovEnd, moovEnd+8)     mdat 盒头（size + 'mdat'）
//	[payloadBase, total)     mdat payload，样本按 VirtOffset 升序交错排列
type vmp4Session struct {
	entry   *streamEntry
	m       *ParsedMp4
	layout  *VirtualLayout
	ftyp    []byte
	moov    []byte
	mdatHdr []byte
	// lastUsed 最近取用的 unix 秒戳，供空闲 TTL 淘汰。
	lastUsed atomic.Int64
}

// touch 刷新最近取用时间。
func (se *vmp4Session) touch() {
	se.lastUsed.Store(time.Now().Unix())
}

// vmp4Session 取（或构建并缓存）一条流的虚拟 MP4 会话。
func (s *Service) vmp4Session(ctx context.Context, entry *streamEntry) (*vmp4Session, error) {
	key := cacheFileKey(entry)
	if v, ok := s.vmp4Sessions.Load(key); ok {
		se := v.(*vmp4Session)
		se.touch()
		return se, nil
	}
	se, err := s.buildVmp4Session(ctx, entry)
	if err != nil {
		return nil, err
	}
	se.lastUsed.Store(time.Now().Unix())
	s.vmp4Sessions.Store(key, se)
	return se, nil
}

// pruneVmp4Sessions 淘汰空闲超过 TTL 的虚拟 MP4 会话。
func (s *Service) pruneVmp4Sessions() {
	cutoff := time.Now().Add(-vmp4SessionTTL).Unix()
	s.vmp4Sessions.Range(func(k, v any) bool {
		se := v.(*vmp4Session)
		if se.lastUsed.Load() < cutoff {
			s.vmp4Sessions.Delete(k)
		}
		return true
	})
}

func (s *Service) buildVmp4Session(ctx context.Context, entry *streamEntry) (*vmp4Session, error) {
	buildStart := time.Now()
	m, err := s.loadParsedMoov(ctx, entry)
	if err != nil {
		return nil, err
	}
	layout := BuildVirtualLayout(m)
	moov := BuildProgressiveMoov(m, layout)
	s.logger.Printf("vmp4 session build episode=%s samples=%d moov=%dB %s", entry.episodeID, len(layout.Samples), len(moov), time.Since(buildStart).Round(time.Millisecond))
	return &vmp4Session{
		entry:   entry,
		m:       m,
		layout:  layout,
		ftyp:    buildFtyp(),
		moov:    moov,
		mdatHdr: buildMdatHeader(layout.MdatBytes),
	}, nil
}

// TotalBytes 虚拟文件总字节数。
func (se *vmp4Session) TotalBytes() uint64 { return se.layout.TotalBytes() }

// MoovEnd moov 盒结束偏移（即 mdat 盒头起始）。
func (se *vmp4Session) MoovEnd() uint64 { return uint64(len(se.ftyp)) + uint64(len(se.moov)) }

// PayloadBase mdat payload 起始偏移。
func (se *vmp4Session) PayloadBase() uint64 { return se.layout.MdatPayloadBase() }

// writeFull 以流式分块方式回吐整集明文：先写 ftyp/moov/mdat 头静态段，再按批取样本
// 明文，写一批刷新一批，不在内存拼装整集。返回写入或回源过程中的首个错误。
func (se *vmp4Session) writeFull(ctx context.Context, w http.ResponseWriter, svc *Service) error {
	for _, seg := range [][]byte{se.ftyp, se.moov, se.mdatHdr} {
		if _, err := w.Write(seg); err != nil {
			return err
		}
	}
	fl, _ := w.(http.Flusher)
	// 静态段先刷出，让浏览器尽快拿到 moov 解析 metadata，不等首批样本。
	if fl != nil {
		fl.Flush()
	}

	samples := se.layout.Samples
	for start := 0; start < len(samples); start += vmp4FullBatchSamples {
		end := start + vmp4FullBatchSamples
		if end > len(samples) {
			end = len(samples)
		}
		plains, err := svc.vmp4SamplesPlain(ctx, se.entry, samples[start:end])
		if err != nil {
			return err
		}
		for _, p := range plains {
			if _, err := w.Write(p); err != nil {
				return err
			}
		}
		if fl != nil {
			fl.Flush()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	return nil
}

// buildFtyp 生成 28 字节 ftyp 盒（对齐上游渐进 MP4 的 ftypBoxSize）。
func buildFtyp() []byte {
	var payload bytes.Buffer
	payload.WriteString("mp41") // major brand
	payload.Write([]byte{0, 0, 0, 1})
	payload.WriteString("isom")
	payload.WriteString("iso5")
	payload.WriteString("mp41")
	var b bytes.Buffer
	mp4WriteBox(&b, "ftyp", payload.Bytes())
	return b.Bytes()
}

// buildMdatHeader 生成 8 字节 mdat 盒头（32 位 size + 'mdat'），payload 为样本明文总长。
func buildMdatHeader(payloadBytes uint64) []byte {
	hdr := make([]byte, 8)
	mp4PutU32(hdr, 0, uint32(8+payloadBytes))
	copy(hdr[4:8], "mdat")
	return hdr
}

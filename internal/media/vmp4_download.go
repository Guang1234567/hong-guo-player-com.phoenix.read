package media

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/vmp4"
)

// ServeVMP4Download 自建流式落盘管道，把整集解密为明文 MP4；不经过 ServeVMP4Play，也不调用 ffmpeg。
//
// 流程：校验 token / 编码 / 音轨 → 拉 moov 解析样本表 → 生成明文 ftyp/moov/mdat 头 →
// 单条连续流回源 mdat 密文 → 逐样本解密并按序写盘 → 校验字节数后 rename 提交。
// 回源边读边解边写，不在内存囤整集密文或明文；下载路径不写样本磁盘缓存。
//
// 落盘布局：<HOME>/Downloads/huo_guo_downloads/<剧名>_<seriesID>/<第N集>_<episodeID>.mp4
func (s *Service) ServeVMP4Download(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}
	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持下载", http.StatusNotImplemented)
		return
	}
	// 独立音轨仍走旧 ffmpeg 兜底，不进入本按需解密落盘管道。
	if entry.audioURL != "" {
		http.Error(w, "separate audio track unsupported in vmp4", http.StatusNotImplemented)
		return
	}

	title := strings.TrimSpace(r.URL.Query().Get("title"))
	seriesID := strings.TrimSpace(r.URL.Query().Get("series_id"))
	if seriesID == "" {
		seriesID = entry.seriesID
	}
	episodeID := strings.TrimSpace(r.URL.Query().Get("episode"))
	if episodeID == "" {
		episodeID = entry.episodeID
	}
	ep := strings.TrimSpace(r.URL.Query().Get("ep"))

	dirName := sanitizeFilename(fmt.Sprintf("%s_%s", title, seriesID))
	if dirName == "" {
		dirName = sanitizeFilename(seriesID)
	}
	fileName := sanitizeFilename(fmt.Sprintf("第%s集_%s.mp4", ep, episodeID))
	if fileName == "" {
		fileName = fmt.Sprintf("episode_%s.mp4", episodeID)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		http.Error(w, "resolve home dir: "+err.Error(), http.StatusInternalServerError)
		return
	}
	dir := filepath.Join(home, "Downloads", "huo_guo_downloads", dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		http.Error(w, "create download dir: "+err.Error(), http.StatusInternalServerError)
		return
	}
	final := filepath.Join(dir, fileName)
	part := final + ".part"

	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		http.Error(w, "create temp file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	ctx := r.Context()
	started := time.Now()

	// abort 关闭并删除半成品，回写错误响应。
	abort := func(code int, msg string) {
		_ = f.Close()
		_ = os.Remove(part)
		http.Error(w, msg, code)
	}

	// 1. 解析样本表（复用 moov 缓存，不下载整集）。
	parsed, err := s.loadParsedMoov(ctx, entry)
	if err != nil {
		abort(http.StatusBadGateway, "parse moov: "+err.Error())
		return
	}

	// 2. 布局与明文容器头。
	layout := vmp4.BuildVirtualLayout(parsed)
	moov := vmp4.BuildProgressiveMoov(parsed, layout)
	samples := layout.Samples
	if len(samples) == 0 {
		abort(http.StatusBadGateway, "empty media")
		return
	}
	ftyp := vmp4.FtypBox()
	mdatHdr := vmp4.MdatHeader(layout.MdatBytes)

	if _, err := f.Write(ftyp); err != nil {
		abort(http.StatusInternalServerError, "write ftyp: "+err.Error())
		return
	}
	if _, err := f.Write(moov); err != nil {
		abort(http.StatusInternalServerError, "write moov: "+err.Error())
		return
	}
	if _, err := f.Write(mdatHdr); err != nil {
		abort(http.StatusInternalServerError, "write mdat header: "+err.Error())
		return
	}

	dec, err := s.decryptorFor(entry.keyHex)
	if err != nil {
		abort(http.StatusBadGateway, "decryptor: "+err.Error())
		return
	}

	// 3. 单条连续流回源整集 mdat 密文。
	srcStart := samples[0].SrcOffset
	last := samples[len(samples)-1]
	srcEnd := last.SrcOffset + uint64(last.Size) - 1
	body, base, err := s.fetchSourceStream(ctx, entry, int64(srcStart), int64(srcEnd))
	if err != nil {
		abort(http.StatusBadGateway, "fetch source: "+err.Error())
		return
	}
	defer body.Close()

	reader := bufio.NewReader(body)
	cur := base
	var written uint64

	for i := range samples {
		vs := &samples[i]

		// 跳过样本之间的对齐空洞。
		if vs.SrcOffset > uint64(cur) {
			gap := int64(vs.SrcOffset) - cur
			if _, err := io.CopyN(io.Discard, reader, gap); err != nil {
				abort(http.StatusBadGateway, "skip gap: "+err.Error())
				return
			}
		}

		cipher := make([]byte, int(vs.Size))
		if _, err := io.ReadFull(reader, cipher); err != nil {
			abort(http.StatusBadGateway, "read sample: "+err.Error())
			return
		}
		cur = int64(vs.SrcOffset) + int64(vs.Size)

		var plain []byte
		if dec != nil && len(vs.IV) > 0 {
			p, err := dec.Decrypt(cipher, vs.IV, vs.Subs)
			if err != nil {
				abort(http.StatusBadGateway, "decrypt: "+err.Error())
				return
			}
			plain = p
		} else {
			plain = cipher
		}

		if _, err := f.Write(plain); err != nil {
			abort(http.StatusInternalServerError, "write sample: "+err.Error())
			return
		}
		written += uint64(vs.Size)
	}

	if written != layout.MdatBytes {
		abort(http.StatusBadGateway, fmt.Sprintf("size mismatch: wrote %d, want %d", written, layout.MdatBytes))
		return
	}

	if err := f.Close(); err != nil {
		_ = os.Remove(part)
		http.Error(w, "close file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// Windows 下 rename 不能覆盖已存在目标，先删旧文件再提交。
	_ = os.Remove(final)
	if err := os.Rename(part, final); err != nil {
		_ = os.Remove(part)
		http.Error(w, "commit file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.logger.Printf("vmp4 download episode=%s samples=%d bytes=%d %s",
		entry.episodeID, len(samples), written, time.Since(started).Round(time.Millisecond))

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": final})
}

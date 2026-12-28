package media

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ServeDownload 整集落盘下载：复用 vffgo 原壳计划，把上游明文渐进 MP4 流式写盘。
//
// 与在线 vffgo 同一套原壳口径：盒边界/偏移/间隙/总长度原样保留，对外偏移即上游偏移；
// 头部补丁（fourcc 回写、sinf/senc/saiz/saio/pssh 废成 free）+ span 就地 CTR 解密，
// clear 段与盒间隙原样透传。不重排样本、不重建 moov。
// 回源边解边写，不在内存囤整集密文或明文；下载路径不写样本磁盘缓存。
//
// 落盘布局：<HOME>/Downloads/huo_guo_downloads/<剧名>_<seriesID>/<第N集>_<episodeID>.mp4
func (s *Service) ServeDownload(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok || time.Now().After(entry.expiresAt) {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
		return
	}
	// 私有编码（bytevc2）准入仍按 vffgo 口径拦截；独立音轨不走本直喂落盘管道。
	if isUnsupportedCodec(entry.codec) {
		http.Error(w, "该清晰度为私有编码(bytevc2)，暂不支持下载", http.StatusNotImplemented)
		return
	}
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

	written, err := s.DownloadVffGoOriginalShell(ctx, entry, f)
	if err != nil {
		abort(http.StatusBadGateway, "download original shell: "+err.Error())
		return
	}
	if written == 0 {
		abort(http.StatusBadGateway, "empty media")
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

	s.logger.Printf("vmp4 download episode=%s bytes=%d %s",
		entry.episodeID, written, time.Since(started).Round(time.Millisecond))

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": final})
}

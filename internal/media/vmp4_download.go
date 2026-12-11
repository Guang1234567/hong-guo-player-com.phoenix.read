package media

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// downloadRecorder 包裹 ServeVMP4Play 的 ResponseWriter：响应头与状态先暂存，
// 成功路径的媒体字节直接落盘，不回传给浏览器；失败响应体丢弃。落盘结果由
// ServeVMP4Download 统一判定后再回写 JSON。
type downloadRecorder struct {
	file     *os.File
	header   http.Header
	status   int
	writeErr error
}

func (d *downloadRecorder) Header() http.Header { return d.header }

func (d *downloadRecorder) WriteHeader(code int) { d.status = code }

func (d *downloadRecorder) Write(p []byte) (int, error) {
	if d.status == 0 {
		d.status = http.StatusOK
	}
	// 非 2xx 是错误响应，其文本不当媒体字节落盘。
	if d.status < 200 || d.status >= 300 {
		return len(p), nil
	}
	n, err := d.file.Write(p)
	if err != nil {
		d.writeErr = err
	}
	return n, err
}

// ServeVMP4Download 基于 vmp4 链路把整集明文 MP4 落盘到本机 Downloads 目录。
// 复用 ServeVMP4Play 完成 token 校验、编码 / 音轨兜底判定与按需解密分发；本方法只在
// 其外层包一层落盘拦截器，不改动 ServeVMP4Play 及其下游。
//
// 落盘布局：<HOME>/Downloads/<剧名>_<seriesID>/<第N集>_<episodeID>.mp4
// 先写 .part 临时文件，失败回滚删除；成功再 rename 为最终文件（覆盖同名旧文件）。
func (s *Service) ServeVMP4Download(w http.ResponseWriter, r *http.Request, token string) {
	entry, ok := s.lookupEntry(token)
	if !ok {
		http.Error(w, "stream token expired or not found", http.StatusNotFound)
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

	rec := &downloadRecorder{file: f, header: http.Header{}}
	// 复用播放链路：校验、解密、会话与字节分发全部由 ServeVMP4Play 完成，此处不改其逻辑。
	// 派生一份带 Range: bytes=0- 的请求，使下游走开放区间流式分支；Clone 不污染原始请求。
	playReq := r.Clone(r.Context())
	playReq.Header.Set("Range", "bytes=0-")
	s.ServeVMP4Play(rec, playReq, token)

	closeErr := f.Close()
	success := rec.status >= 200 && rec.status < 300 && rec.writeErr == nil && closeErr == nil
	if !success {
		_ = os.Remove(part)
		// 透传播放链路给出的错误状态；未知错误按 500 处理。
		status := rec.status
		if status == 0 || status < 200 || status >= 300 {
			if status == 0 {
				status = http.StatusInternalServerError
			}
			http.Error(w, "download failed", status)
		}
		return
	}

	// Windows 下 rename 不能覆盖已存在目标，先删旧文件再提交。
	_ = os.Remove(final)
	if err := os.Rename(part, final); err != nil {
		_ = os.Remove(part)
		http.Error(w, "commit file: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": final})
}

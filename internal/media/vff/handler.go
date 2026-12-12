package vff

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// ServeSource vff play 入口（方案甲）：每条请求新建一条 Demuxer，库内解密 + 库内
// remux 成 fMP4 流回吐浏览器，请求结束即关闭连接，不跨请求复用。Muxer 按本请求
// 新建、写完关闭。
//
// seek：开放区间 bytes=L- 时，查本次锚点对照表得到不晚于 L 的最近关键帧，按其展示
// 时间做时间戳定位（mov+http 不支持 BYTE seek）；表为空或 seek 失败则保持当前位置
// 顺序读。fMP4 流长度运行时才确定，本入口统一回 200 顺序流，不发 Content-Length。
//
// token 校验、过期与编码/独立音轨兜底由上层 media 完成；本方法只取会话并驱动流水线。
func (m *Manager) ServeSource(w http.ResponseWriter, r *http.Request, src Source) {
	start := time.Now()
	m.backend.Logf("vff req episode=%s range=%s", src.EpisodeID, r.Header.Get("Range"))

	se, err := m.Session(src)
	if err != nil {
		m.backend.Logf("vff open session episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vff session unavailable", http.StatusBadGateway)
		return
	}
	defer se.Close() // 方案甲：本次请求结束即释放刚打开的连接，不复用。

	rng := parseByteRange(r.Header.Get("Range"), 0) // 总长度未知，开放区间不做上界校验
	if rng.bad {
		http.Error(w, "range unsatisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}

	// 起点定位，优先级：
	//  1. 前端续播带的 ?start=<秒>：直接按时间戳 seek 到该秒附近关键帧（不依赖锚点表）；
	//  2. 浏览器字节 Range（bytes=L-）：查本次锚点对照表得最近关键帧的展示时间再 seek；
	//  3. 从头播放：新会话本就在开头，无需复位。
	// mov demuxer + http 不支持 BYTE seek（返回 EINVAL），统一走锚点/秒数的时间戳定位；
	// 无锚点、时间戳缺失或 seek 失败则保持当前位置顺序读。
	startSec := parseStartSec(r)
	switch {
	case startSec > 0:
		if err := se.SeekSeconds(startSec); err != nil {
			m.backend.Logf("vff seekStart episode=%s sec=%.2f: %v (fallback to current position)",
				src.EpisodeID, startSec, err)
		}
	case rng.valid && rng.lo > 0:
		if a, ok := se.Anchors().lookupEntry(int64(rng.lo)); ok && a.ptsUs >= 0 {
			seekSec := float64(a.ptsUs) / binding.TimeBase
			if err := se.SeekSeconds(seekSec); err != nil {
				m.backend.Logf("vff seekTime episode=%s sec=%.2f srcPos=%d: %v (fallback to current position)",
					src.EpisodeID, seekSec, a.srcPos, err)
			}
		}
	}

	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=1800")

	mux, err := NewMuxer(se.Demuxer(), w)
	if err != nil {
		m.backend.Logf("vff new muxer episode=%s: %v", src.EpisodeID, err)
		http.Error(w, "vff muxer unavailable", http.StatusBadGateway)
		return
	}
	// 挂本次锚点表：remux 过程中累积 输出水位 ↔ 关键帧定位 对照。
	mux.anchors = se.Anchors()

	// 不在这里显式 WriteHeader：NewMuxer 写封装头时经 AVIO 回调首次 Write 会隐式
	// 置 200；若再显式写一次会触发 http "superfluous WriteHeader"。Header 已在上面
	// 设好，首次 Write 前生效。NewMuxer 失败分支尚未写 body，可正常回 502。
	m.backend.Logf("vff remux start episode=%s %s", src.EpisodeID, time.Since(start).Round(time.Millisecond))

	if err := se.WithDemuxer(func(dem *binding.Demuxer) error { return RemuxAndClose(dem, mux) }); err != nil {
		if mux.OutPos() == 0 {
			// 首包前失败：响应体尚未写出，状态码还能改，回 502 让前端收到明确错误。
			m.backend.Logf("vff remux failed episode=%s: %v (502, no body)", src.EpisodeID, err)
			http.Error(w, "vff stream unavailable", http.StatusBadGateway)
			return
		}
		// 流中失败：已回出部分 fMP4 分片，200 头已提交，无法再改状态码；主动断连结束
		// 响应，并在日志标注 partial，避免浏览器无限 pending 等后续分片。
		m.backend.Logf("vff remux failed episode=%s: %v (partial, outPos=%d, connection closed)",
			src.EpisodeID, err, mux.OutPos())
		return
	}
	m.backend.Logf("vff remux done episode=%s anchors=%d outPos=%d",
		src.EpisodeID, mux.anchors.len(), mux.OutPos())
}

// parseStartSec 解析 URL 查询参数 start=<秒>，用于切路线/重播时从指定位置续播；
// 缺失、非法或为负时返回 0（表示从头开始）。
func parseStartSec(r *http.Request) float64 {
	raw := strings.TrimSpace(r.URL.Query().Get("start"))
	if raw == "" {
		return 0
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v < 0 {
		return 0
	}
	return v
}

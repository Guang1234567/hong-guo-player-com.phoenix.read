// Package vff 是与 vmp4 并行的另一条媒体技术路线（ffmpeg 库路线）。
//
// 与 vmp4 的纯 Go 解封装/解密不同，vff 通过 LoadLibrary 动态加载本机 ffmpeg
// 的 libavformat / libavcodec / libavutil 库完成解封装、库内 CENC 解密，再由
// 库内 muxer 重新封装成 fMP4 字节流；Go 只做胶水与 HTTP 代理。本路线：
//
//   - 保持纯 Go 构建（CGO_ENABLED=0），不打开 cgo；
//   - 不引用、不退回 vmp4 的 Go CENC 解密层，也不用 Go 拼接容器盒；
//   - 与 vmp4 是并行可切换关系，互不替换；
//   - 目前仅 Windows 接入 dll，其他平台绑定返回不支持。
//
// 模块划分：
//
//   - binding（internal/media/ffmpeg_binding）：公共 dll 懒加载、符号解析、C ABI
//     镜像、解封装会话（Demuxer）与底层 C 原语；vff 与 vffmse 共同依赖，路线间隔离。
//   - session.go   ：单次请求会话（持有本次打开的 Demuxer 与锚点表，请求结束关闭）
//   - muxer.go     ：输出封装会话（库内重组装 fMP4 + 自定义 AVIO 回调）
//   - remux.go     ：demuxer → muxer 顺序重封装流水线
//   - manager.go   ：配置注入 + 每请求新建会话的生命周期管理（方案甲，不复用连接）
//   - probe.go     ：绑定探针统计（阶段 0 验证用）
//   - anchors.go   ：关键帧锚点对照表（输出水位 ↔ 源定位）
//   - range.go     ：HTTP Range 字节区间解析
package vff

import "time"

// Source 一条待播放流在 vff 子包所需的信息视图（上层 streamEntry 的投影）。
type Source struct {
	SeriesID   string
	EpisodeID  string
	Definition string
	Codec      string
	URL        string
	BackupURL  string
	AudioURL   string
	KeyHex     string
	ExpiresAt  time.Time
}

// Backend vff 子包回落到上层 media 服务的能力端口；反向不依赖上层包。
//
// 路线甲下解封装、解密、封装全部在 ffmpeg 库内完成，Go 侧不需要样本表；
// 这里只注入日志打点能力。
type Backend interface {
	// Logf 日志打点，对齐上层 logger.Printf。
	Logf(format string, args ...any)
}

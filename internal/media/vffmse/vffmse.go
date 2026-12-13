// Package vffmse 是与 vmp4（纯 Go）、vff（ffmpeg 库 remux 直喂）并行的第三条媒体
// 技术路线，三者同级平等、可切换，互不替换。
//
// 技术架构（参照 mpv demux_lavf，决策层一比一照搬 mpv）：
//
//   - 后端：libavformat demux 打开源、库内解密、读包；前端传目标秒，后端在新会话内
//     BACKWARD seek 到关键帧后按需读出一片；**不预切段、不出段清单**，也不回填成对外
//     字节寻址的渐进 MP4，不复用 vff 的锚点/连续流 muxer 那套对齐记账。
//   - 输出：仍需产出 fMP4 init 段（ftyp+moov）+ 分片（moof+mdat）供浏览器 MSE
//     appendBuffer——浏览器沙箱不能吃裸 AVPacket，这层容器封装绕不开；单片起点对齐
//     关键帧，时长/字节封顶后顺延到下一关键帧收片，不做连续可寻址字节流。
//   - 前端：独立一套可插拔三层（Transport / Policy / Engine），不复用旧 proxy MSE
//     适配器；Policy 接口可动态替换（首任 MpvDemuxPolicy，未来可加 VlcDemuxPolicy）。
//
// 约束：保持纯 Go 构建（CGO_ENABLED=0），不开 cgo、不 spawn ffmpeg.exe 子进程、
// 不引用 vmp4 的 Go CENC 解密层；dll 懒加载/符号/ABI 镜像/底层原语统一依赖公共包
// internal/media/ffmpeg_binding，与 vff 共享底层但上层路线隔离。
package vffmse

import (
	"context"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// Source 一条待播放流在 vffmse 子包所需的信息视图（上层 streamEntry 的投影）。
// 字段与 vff.Source 对齐；独立音轨（AudioURL != ""）本期直接 501 拒绝，不进入链路。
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

// Backend vffmse 子包回落到上层 media 服务的能力端口；反向不依赖上层包。
//
// demux/解密/封装仍在 ffmpeg 库内完成；样本表（静态 moov 解析结果）仅用于关键帧/DTS
// 定位、接缝锚点与边界预告，取包链路不改成按 byteRange 回源。表由上层缓存，不可用时报错，
// 由 play 回退库内现场 seek 路径。
type Backend interface {
	// Logf 日志打点，对齐上层 logger.Printf。
	Logf(format string, args ...any)
	// ParsedMoovVffMse 按需回源解析并返回静态样本表（结果缓存由上层负责）。
	ParsedMoovVffMse(ctx context.Context, src Source) (*mp4box.ParsedMp4, error)
}

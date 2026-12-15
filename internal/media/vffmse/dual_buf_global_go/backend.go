// Package dual_buf_global_go 是双 SB 全局连续轴的纯 Golang 后端通路：不依赖 ffmpeg 库/
// 进程、不开 cgo。流程为静态样本表关键帧定位 → Range 回源密文 → CENC-AES-CTR 逐样本解密
// → 中立包 mp4box 组双轨 fMP4，前端双 SourceBuffer 消费；分片 tfdt 自带整集绝对解码基准，
// 前端 timestampOffset 置 0。
//
// 与 dual_buf_global（ffmpeg 库内 demux/remux）出口契约一致：双块 body 布局、长度头与
// 锚点头完全对齐，前端编排可复用同一套双 SB 引擎。
package dual_buf_global_go

import (
	"context"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// Source 一条待播放流在本子包所需的信息视图（与 vffmse.Source / vmp4.Source 同形）。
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

// Decryptor CENC-AES-128-CTR 样本解密器；iv 为空时实现侧原样返回。
type Decryptor interface {
	// Decrypt 解密单个样本；subs 为 nil/空表示整样本按流加密。
	Decrypt(sample []byte, iv []byte, subs []mp4box.SubsampleRange) ([]byte, error)
}

// Backend 回落到上层 media 服务的能力端口；子包反向不依赖上层包，便于整目录拷贝复用。
type Backend interface {
	// FetchSource 回源上游取 [start,end] 字节（密文），backupURL 依次重试；返回数据与
	// Content-Range 对齐后的实际起始偏移。
	FetchSource(ctx context.Context, src Source, start, end int64) (raw []byte, base int64, err error)
	// Decryptor 按 keyHex 取复用解密器；keyHex 为空返回 (nil, nil)（不加密）。
	Decryptor(keyHex string) (Decryptor, error)
	// ParsedMoov 按需回源解析并返回静态样本表（结果缓存由上层负责），不下载整集、不落盘。
	ParsedMoov(ctx context.Context, src Source) (*mp4box.ParsedMp4, error)
	// Logf 日志打点，对齐上层 logger.Printf。
	Logf(format string, args ...any)
}

// Package vffgo 是纯 Go、不依赖 ffmpeg 的渐进 MP4 直喂通路：按需回源、CENC-AES-CTR
// 解密样本，对外伪装成完整明文渐进 MP4，原生 <video>.src 直喂并支持原生字节 Range。
//
// 分层约定（构想 A）：
//   - 本包是子 mux（数据面内核 + 独立随机端口会话外壳），不反向依赖上层 media 服务，也不 import api。
//   - 回源、解密器、moov 解析、查表投影与准入判定都经 Backend 接口由上层注入，可整目录移植。
//   - 不出现 *sdk.Client 类型。
package vffgo

import (
	"context"
	"crypto/cipher"
	"io"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// Source 一条待播放流在 vffgo 子包所需的信息视图（上层 streamEntry 的裁剪投影）。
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

// Decryptor CENC-AES-128-CTR 样本/区间解密器（上层 cencDecryptor 实现该接口）。
type Decryptor interface {
	// Decrypt 解密单个样本；iv 为空时原样返回。subs 为 nil/空表示整样本按流加密。
	// 旧自拼链路使用；原样代理链路改走 Block 做 span 级区间 CTR 解密。
	Decrypt(sample []byte, iv []byte, subs []mp4box.SubsampleRange) ([]byte, error)
	// Block 暴露底层 AES-128 分组密码，供原样代理在原始字节缓冲上做区间就地解密。
	Block() cipher.Block
}

// Backend vffgo 子包回落到上层服务的能力端口。上层 media.Service 实现本接口并注入 Manager。
// 准入判定（过期 / 私有编码 / 独立音轨）留在上层 adapter，子包只做计划构建与字节 Range 分发。
type Backend interface {
	// FetchSource 回源上游取 [start,end] 字节（密文或明文），backupURL 依次重试；
	// 返回数据、Content-Range 对齐后的实际起始偏移，以及上游总字节数 total（不可解析为 0）。
	FetchSource(ctx context.Context, src Source, start, end int64) (raw []byte, base int64, total int64, err error)
	// FetchStream 流式回源上游 [start,end]，返回顺序读取的响应体与 Content-Range 对齐起始偏移；
	// 调用方负责关闭 body。在线开放区间按固定块边读边解边吐，不在内存囤整集。
	FetchStream(ctx context.Context, src Source, start, end int64) (rc io.ReadCloser, base int64, err error)
	// Decryptor 按 keyHex 取复用解密器；keyHex 为空返回 (nil, nil)（不加密）。
	Decryptor(keyHex string) (Decryptor, error)
	// ParsedMoov 按需回源并解析样本表（结果缓存由上层负责），不下载整集、不落盘。
	ParsedMoov(ctx context.Context, src Source) (*mp4box.ParsedMp4, error)
	// Logf 日志打点，对齐上层 logger.Printf。
	Logf(format string, args ...any)
}

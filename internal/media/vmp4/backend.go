// Package vmp4 实现方案 B「虚拟可寻址 MP4 透明代理」：对外伪装成完整明文渐进 MP4，
// 按浏览器字节 Range 按需回源、解密样本并回填二级缓存，原生 <video>.src 直喂即可解码。
//
// 本包不反向依赖上层 media 服务：回源、解密器、moov 解析与日志都经 Backend 接口
// 由上层注入，因而可整目录拷贝到其他项目，只需自行实现 Backend 适配层。
package vmp4

import (
	"context"
	"time"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/mp4box"
)

// Source 一条待播放流在 vmp4 子包所需的信息视图（上层 streamEntry 的裁剪投影）。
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

// Decryptor CENC-AES-128-CTR 样本解密器（上层 cencDecryptor 实现该接口）。
type Decryptor interface {
	// Decrypt 解密单个样本；iv 为空时原样返回。subs 为 nil/空表示整样本按流加密。
	Decrypt(sample []byte, iv []byte, subs []mp4box.SubsampleRange) ([]byte, error)
}

// Backend vmp4 子包回落到上层服务的能力端口。上层 media.Service 实现本接口并注入 Manager。
type Backend interface {
	// FetchSource 回源上游取 [start,end] 字节（密文或明文），backupURL 依次重试；
	// 返回数据与 Content-Range 对齐后的实际起始偏移。
	FetchSource(ctx context.Context, src Source, start, end int64) (raw []byte, base int64, err error)
	// Decryptor 按 keyHex 取复用解密器；keyHex 为空返回 (nil, nil)（不加密）。
	Decryptor(keyHex string) (Decryptor, error)
	// ParsedMoov 按需回源并解析样本表（结果缓存由上层负责），不下载整集、不落盘。
	ParsedMoov(ctx context.Context, src Source) (*mp4box.ParsedMp4, error)
	// Logf 日志打点，对齐上层 logger.Printf。
	Logf(format string, args ...any)
}

package vff

import (
	"sync/atomic"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// Session 是单次播放请求持有的输入解封装会话（方案甲）：对应一条刚打开的
// Demuxer 连接，生命周期限定在本次 HTTP 请求内，结束即 Close，不跨请求复用。
//
// 一条会话只被一个请求 goroutine 使用，无需加锁串行化；锚点对照表随本次会话
// 新建，仅在本请求内用于字节偏移 ↔ 关键帧定位。
type Session struct {
	source  Source
	dem     *binding.Demuxer
	anchors *anchorTable
	closed  atomic.Bool
}

// Source 返回会话对应的流视图。
func (se *Session) Source() Source { return se.source }

// Anchors 返回会话持有的锚点对照表（供 muxer 记账与查表）。
func (se *Session) Anchors() *anchorTable { return se.anchors }

// Demuxer 返回会话持有的解封装会话。
func (se *Session) Demuxer() *binding.Demuxer { return se.dem }

// ReadPacket 读取下一个明文包；到结尾返回 io.EOF。
func (se *Session) ReadPacket() (*binding.Packet, error) { return se.dem.ReadPacket() }

// SeekSeconds 在当前连接上定位到目标之前最近的关键帧；失败后库内自动去
// BACKWARD 标志重试，成功后 flush 丢内部缓冲。
func (se *Session) SeekSeconds(seconds float64) error { return se.dem.SeekSeconds(seconds) }

// SeekBytes 按源文件字节偏移定位（BYTE 模式）；offset 为输入源文件偏移。
func (se *Session) SeekBytes(offset int64) error { return se.dem.SeekBytes(offset) }

// WithDemuxer 持有底层 Demuxer 执行 fn。方案甲单请求独占会话，直接透传；
// 保留该入口以便后续需要时串联访问。
func (se *Session) WithDemuxer(fn func(*binding.Demuxer) error) error { return fn(se.dem) }

// Close 释放底层 Demuxer 连接；可重复调用。
func (se *Session) Close() {
	if !se.closed.CompareAndSwap(false, true) {
		return
	}
	se.dem.Close()
}

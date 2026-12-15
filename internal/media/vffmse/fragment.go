package vffmse

import (
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// FragmentMuxer 单 sb 通路：视频、音频混装进同一个 fMP4，前端一条 SourceBuffer 接收。
// 封装/剥离/归一化等全部逻辑复用 fragmentCore 共享内核（fragment_core.go），本文件只负责
// 混装构造；双 sb 单轨通路见 dual_fragment.go 的 TrackFragmentMuxer。
type FragmentMuxer struct {
	*fragmentCore
}

// NewFragmentMuxer 基于已打开的 Demuxer 构建混装封装器：复制输入视频/音频轨为 fMP4，
// 封装字节写入内存缓冲。调用方用完必须 Close。
func NewFragmentMuxer(dem *binding.Demuxer) (*FragmentMuxer, error) {
	core, err := newFragmentCore(dem, -1)
	if err != nil {
		return nil, err
	}
	return &FragmentMuxer{fragmentCore: core}, nil
}

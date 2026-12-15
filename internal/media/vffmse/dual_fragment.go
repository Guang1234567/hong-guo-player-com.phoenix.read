package vffmse

import (
	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// TrackFragmentMuxer 双 sb 通路：只复制单一媒体类型（视频或音频）的 fMP4 封装器。
// 双 sb 路线下视频、音频各建一个本类型实例，分别喂对应 SourceBuffer；封装/剥离/归一化
// 等全部逻辑复用 fragmentCore 共享内核，本文件只负责按轨类型构造。
//
// 与单 sb 的 FragmentMuxer（混装视频+音频进同一个 fMP4）并存：两条通路在装配层按需选择，
// 即「单 / 双 sb 自由切换」——旧混装通路用 NewFragmentMuxer，双 sb 通路用 NewTrackFragmentMuxer。
type TrackFragmentMuxer struct {
	*fragmentCore
}

// NewTrackFragmentMuxer 构建只复制单一媒体类型的单轨 fMP4 封装器：
// trackType 传 binding.MediaTypeVideo / MediaTypeAudio。该类型无可用轨时返回错误，
// 调用方据此决定是否跳过该轨（音频轨可选）。
func NewTrackFragmentMuxer(dem *binding.Demuxer, trackType int) (*TrackFragmentMuxer, error) {
	core, err := newFragmentCore(dem, trackType)
	if err != nil {
		return nil, err
	}
	return &TrackFragmentMuxer{fragmentCore: core}, nil
}

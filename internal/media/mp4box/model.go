// Package mp4box 存放与具体链路无关的 MP4 解析数据模型与盒字节编码辅助。
//
// 它是 media（MSE fMP4 兜底）与 vmp4（方案 B 虚拟可寻址 MP4）两条链路共享的中立层，
// 不依赖 Service、回源或解密，可整目录拷贝到其他 MP4 相关项目复用。
package mp4box

// SubsampleRange 描述一个样本内一段 clear / encrypted 字节（对齐前端 SubsampleRange）。
type SubsampleRange struct {
	Clear     uint16
	Encrypted uint32
}

// Mp4Sample 描述一个样本（对齐上游 Mp4Sample）。
type Mp4Sample struct {
	Index      int
	Offset     uint64 // 文件内绝对字节偏移
	Size       uint32
	Dts        uint64
	CtsOffset  int32
	Duration   uint32
	IsSync     bool
	IV         []byte           // 每样本 IV（CENC），未保护时为 nil
	Subsamples []SubsampleRange // subsample 加密分段；nil 表示整样本按流加密
}

// ParsedTrack 解析出的一条轨（视频或音频，对齐上游 ParsedTrack）。
type ParsedTrack struct {
	ID        uint32
	Type      string // "video" | "audio"
	Timescale uint32
	Duration  uint64

	Encrypted bool // 该轨是否为 CENC 加密
	IVSize    byte // tenc 默认每样本 IV 长度（8 或 16）

	TkhdBox        []byte // 原始盒字节（组 init 时复用，duration 清零）
	MdhdBox        []byte
	HdlrBox        []byte
	MediaHeaderBox []byte // vmhd / smhd
	CleanStsdBox   []byte // 已剥离 sinf 的明文 stsd 整盒
	Samples        []Mp4Sample
	// StssPresent 标记容器 moov 是否带 stss（同步样本表）。false 表示缺 stss，
	// Samples[*].IsSync 是「全部视为同步」的兜底默认值，不代表真关键帧；
	// libavformat seek 索引在有 stss 时以 stss 为准，缺 stss 时回退 codec 层关键帧。
	StssPresent bool
}

// GopSegment 一个 GOP 段：视频样本区间 + 按时间对齐的音频样本区间（对齐上游 GopSegment）。
type GopSegment struct {
	Index      int
	StartSec   float64
	EndSec     float64
	VideoStart int
	VideoEnd   int // exclusive
	AudioStart int
	AudioEnd   int // exclusive
	MinByte    uint64
	MaxByte    uint64 // inclusive
}

// ParsedMp4 解析结果（对齐上游 ParsedMp4）。
type ParsedMp4 struct {
	DurationSec   float64
	MvhdTimescale uint32
	MvhdBox       []byte // 原始 mvhd 盒字节（渐进 moov 复用，保留真实 timescale/duration）
	VideoTrack    *ParsedTrack
	AudioTrack    *ParsedTrack
	Segments      []GopSegment
}

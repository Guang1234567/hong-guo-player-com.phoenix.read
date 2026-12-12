// Package binding 是 ffmpeg 9.1.0 共享库（libavformat / libavcodec / libavutil）的
// 公共 Go 绑定底层：dll 懒加载、符号解析、C ABI 类型镜像与底层 C 原语薄封装。
//
// 本包只负责「库怎么调」，不含任何业务播放策略：解封装会话（Demuxer）可被多条
// 媒体路线复用；输出封装、流水线、HTTP 入口由各路线子包自行实现。
//
// 保持纯 Go 构建（CGO_ENABLED=0），通过 syscall/LoadLibrary 动态加载，不开 cgo。
package binding

import (
	"errors"
	"unsafe"
)

// ErrUnsupported 当前平台未接入 ffmpeg 库绑定。
var ErrUnsupported = errors.New("binding: ffmpeg library binding is only supported on Windows")

// ffmpeg 9.1.0 的库主版本号（dll 文件名后缀）。升级 ffmpeg 大版本时一并核对。
const (
	AvformatDLL = "avformat-63.dll"
	AvcodecDLL   = "avcodec-63.dll"
	AvutilDLL    = "avutil-61.dll"
)

// 本文件只放与 ffmpeg C ABI 对齐的纯 Go 类型镜像与常量，不含任何 syscall/平台调用。
//
// 布局依据 ffmpeg 9.1.0（avformat-63 / avcodec-63 / avutil-61）头文件：
//   - AVPacket      : libavcodec/packet.h
//   - AVInputFormat  : 不透明指针，Go 侧只持有句柄，不镜像内部布局
//   - AVFormatContext: 不透明指针，Go 侧只持有句柄，不镜像内部布局
//
// 注意：AVPacket 的 sizeof 虽被上游标记为 ABI deprecated，但 9.1 当前布局稳定；
// 若将来升级 ffmpeg 大版本，必须重新核对本结构字段顺序与偏移。

// NoptsValue 时间戳缺失/未知时的取值（int64 最小值）。
const NoptsValue = int64(-1 << 63)

// ErrorEOF = AVERROR_EOF = FFERRTAG('E','O','F',' ')，读包到文件结尾时返回。
// MKTAG('E','O','F',' ') = 0x20464F45，FFERRTAG 取负。
const ErrorEOF = int32(-0x20464F45)

// ErrorEIO = AVERROR(EIO)：底层读写 I/O 错误（连接被断、读超时等），errno 5 取负。
const ErrorEIO = int32(-5)

// ErrorInvalidData = AVERROR_INVALIDDATA = FFERRTAG('I','N','D','A')：解封装读到
// 残缺/非法样本（常伴随上游连接中断、partial file）。
const ErrorInvalidData = int32(-0x41444E49)

// AVPacket flag 取值（packet.h AV_PKT_FLAG_*）。
const (
	PktFlagKey     = 0x0001 // 关键帧
	PktFlagCorrupt = 0x0002
)

// AVMediaType 枚举（avutil/avutil.h），av_find_best_stream 入参。
const (
	MediaTypeVideo = 0
	MediaTypeAudio = 1
)

// TimeBase：libavformat 内部时间基单位（微秒）。av_seek_frame 在参考流为 -1
// 时，时间戳按此单位解释（avutil.h）。
const TimeBase = 1000000

// AVSEEK_FLAG_*（avformat.h）：seek 方向与模式。
const (
	SeekBackward = 1 // 定位到目标时间戳之前（含）的最近关键帧
	SeekByte     = 2 // 时间戳为字节偏移
	SeekAny      = 4 // 允许落到非关键帧
	SeekFrame    = 8 // 时间戳为帧号
)

// AVIOBufferSize 自定义 AVIO 写出缓冲大小（字节）。库通过 write_packet 回调
// 把缓冲灌满后回调一次；缓冲由 Go 侧分配并保活，生命周期跟随封装会话。
const AVIOBufferSize = 32 * 1024

// MovFlags fMP4 封装选项：分片 + 空 moov，使 write_header 先产出可起播的 init 段，
// 之后各 moof 分片顺序流出，适配顺序流式回吐。
const MovFlags = "frag_keyframe+empty_moov+default_base_moof"

// AvPacket 是 AVPacket 在 Go 侧的布局镜像（64 位 Windows，指针 8 字节、int 4 字节）。
// 字段顺序、对齐必须与 C 结构体一致；只读取我们关心的字段，其余保留占位。
type AvPacket struct {
	Buf           unsafe.Pointer // 0  引用计数缓冲（不透明）
	PTS           int64          // 8  展示时间戳（time_base 单位）
	DTS           int64          // 16 解封装时间戳
	Data          unsafe.Pointer // 24 负载指针
	Size          int32          // 32 负载字节数
	StreamIndex   int32          // 36 所属流下标
	Flags         int32          // 40 AV_PKT_FLAG_* 位组合
	_pad0         int32          // 44 对齐填充
	SideData      unsafe.Pointer // 48 侧数据数组指针
	SideDataElems int32          // 56 侧数据条目数
	_pad1         int32          // 60 对齐填充
	Duration      int64          // 64 包时长（time_base 单位）
	Pos           int64          // 72 在流中的字节位置，-1 表示未知
	Opaque        unsafe.Pointer // 80 用户私有指针
	OpaqueRef     unsafe.Pointer // 88 用户私有 AVBufferRef
	TBNum         int32          // 96 包时间基分子
	TBDen         int32          // 100 包时间基分母
}

// Packet 是对外暴露的单包只读视图，屏蔽 C 镜像细节。
type Packet struct {
	StreamIndex int
	Size        int
	PTS         int64
	DTS         int64
	Duration    int64
	Pos         int64
	KeyFrame    bool
	TBNum       int // 包时间基分子（AVPacket.time_base）
	TBDen       int // 包时间基分母
	// Data 指向库内引用计数缓冲，仅在 Unref 前有效；需要留存必须拷贝。
	Data []byte
}

// --- 输出封装通路（muxer）所需的前部结构体镜像 ---
//
// 只镜像我们实际读取/写入的前部字段；尾部不透明部分不镜像。布局依据
// avformat.h 9.1.0（64 位 Windows：指针 8 字节、int 4 字节、按 8 对齐）。

// AvFormatContext 镜像 AVFormatContext 前部（avformat.h:1407）。
// 实测 9.1 64 位布局：ctx_flags@40、nb_streams@44、streams 对齐到 @48。
type AvFormatContext struct {
	AVClass   unsafe.Pointer // 0  const AVClass*
	IFormat   unsafe.Pointer // 8  const AVInputFormat*
	OFormat   unsafe.Pointer // 16 const AVOutputFormat*
	PrivData  unsafe.Pointer // 24 void*
	PB        unsafe.Pointer // 32 AVIOContext*
	CtxFlags  int32          // 40 int
	NbStreams uint32       // 44 unsigned int
	Streams   unsafe.Pointer // 48 AVStream**
}

// AvStream 镜像 AVStream 前部（avformat.h:770）。
type AvStream struct {
	AVClass   unsafe.Pointer // 0  const AVClass*
	Index     int32          // 8  int
	ID        int32          // 12 int
	Codecpar  unsafe.Pointer // 16 AVCodecParameters*
	PrivData  unsafe.Pointer // 24 void*
	TBNum     int32          // 32 AVRational.num
	TBDen     int32          // 36 AVRational.den
	StartTime int64          // 40 int64_t
}

// AvCodecParameters 镜像 AVCodecParameters 最前部（codec_par.h:53）。
// 只需读 codec_type 判断轨类型；参数整体复制由库内 avcodec_parameters_copy 完成。
type AvCodecParameters struct {
	CodecType int32 // 0 enum AVMediaType
}

// FatalError 库调用返回的非 EOF 致命错误，携带原始 ffmpeg 错误码，供上层记录并
// 判定是否需要丢弃、重建会话。EOF 由调用方单独识别，不包成致命错误。
type FatalError struct {
	Op   string
	code int32
}

func (e *FatalError) Error() string { return e.Op + ": ffmpeg code " + itoa(e.code) }

// Code 返回原始 ffmpeg 错误码（AVERROR_*）。
func (e *FatalError) Code() int32 { return e.code }

// NewFatalError 构造一条库调用致命错误，供路线侧在自己的循环里包装库返回码。
func NewFatalError(op string, code int32) *FatalError { return &FatalError{Op: op, code: code} }

// itoa 避免在底层包引入 strconv 依赖（仅错误消息用）。
func itoa(n int32) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

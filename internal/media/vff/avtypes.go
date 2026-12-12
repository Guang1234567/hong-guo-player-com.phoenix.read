package vff

import "unsafe"

// 本文件只放与 ffmpeg C ABI 对齐的纯 Go 类型镜像与常量，不含任何 syscall/平台调用。
//
// 布局依据 ffmpeg 9.1.0（avformat-63 / avcodec-63 / avutil-61）头文件：
//   - AVPacket      : libavcodec/packet.h
//   - AVInputFormat  : 不透明指针，Go 侧只持有句柄，不镜像内部布局
//   - AVFormatContext: 不透明指针，Go 侧只持有句柄，不镜像内部布局
//
// 注意：AVPacket 的 sizeof 虽被上游标记为 ABI deprecated，但 9.1 当前布局稳定；
// 若将来升级 ffmpeg 大版本，必须重新核对本结构字段顺序与偏移。

// AV_NOPTS_VALUE 时间戳缺失/未知时的取值（int64 最小值）。
const avNoptsValue = int64(-1 << 63)

// avErrorEOF = AVERROR_EOF = FFERRTAG('E','O','F',' ')，读包到文件结尾时返回。
// MKTAG('E','O','F',' ') = 0x20464F45，FFERRTAG 取负。
const avErrorEOF = int32(-0x20464F45)

// avErrorEIO = AVERROR(EIO)：底层读写 I/O 错误（连接被断、读超时等），errno 5 取负。
const avErrorEIO = int32(-5)

// avErrorInvalidData = AVERROR_INVALIDDATA = FFERRTAG('I','N','D','A')：解封装读到
// 残缺/非法样本（常伴随上游连接中断、partial file）。
const avErrorInvalidData = int32(-0x41444E49)

// AVPacket flag 取值（packet.h AV_PKT_FLAG_*）。
const (
	avPktFlagKey     = 0x0001 // 关键帧
	avPktFlagCorrupt = 0x0002
)

// AVMediaType 枚举（avutil/avutil.h），av_find_best_stream 入参。
const (
	mediaTypeVideo = 0
	mediaTypeAudio = 1
)

// AV_TIME_BASE：libavformat 内部时间基单位（微秒）。av_seek_frame 在参考流为 -1
// 时，时间戳按此单位解释（avutil.h）。
const avTimeBase = 1000000

// AVSEEK_FLAG_*（avformat.h）：seek 方向与模式。
const (
	avSeekBackward = 1 // 定位到目标时间戳之前（含）的最近关键帧
	avSeekByte     = 2 // 时间戳为字节偏移
	avSeekAny      = 4 // 允许落到非关键帧
	avSeekFrame    = 8 // 时间戳为帧号
)

// avPacket 是 AVPacket 在 Go 侧的布局镜像（64 位 Windows，指针 8 字节、int 4 字节）。
// 字段顺序、对齐必须与 C 结构体一致；只读取我们关心的字段，其余保留占位。
type avPacket struct {
	buf           unsafe.Pointer // 0  引用计数缓冲（不透明）
	pts           int64          // 8  展示时间戳（time_base 单位）
	dts           int64          // 16 解封装时间戳
	data          unsafe.Pointer // 24 负载指针
	size          int32          // 32 负载字节数
	streamIndex   int32          // 36 所属流下标
	flags         int32          // 40 AV_PKT_FLAG_* 位组合
	_pad0         int32          // 44 对齐填充
	sideData      unsafe.Pointer // 48 侧数据数组指针
	sideDataElems int32          // 56 侧数据条目数
	_pad1         int32          // 60 对齐填充
	duration      int64          // 64 包时长（time_base 单位）
	pos           int64          // 72 在流中的字节位置，-1 表示未知
	opaque        unsafe.Pointer // 80 用户私有指针
	opaqueRef     unsafe.Pointer // 88 用户私有 AVBufferRef
	tbNum         int32          // 96 包时间基分子
	tbDen         int32          // 100 包时间基分母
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

// avFormatContext 镜像 AVFormatContext 前部（avformat.h:1407）。
// 实测 9.1 64 位布局：ctx_flags@40、nb_streams@44、streams 对齐到 @48。
type avFormatContext struct {
	avClass  unsafe.Pointer // 0  const AVClass*
	iformat  unsafe.Pointer // 8  const AVInputFormat*
	oformat  unsafe.Pointer // 16 const AVOutputFormat*
	privData unsafe.Pointer // 24 void*
	pb       unsafe.Pointer // 32 AVIOContext*
	ctxFlags int32          // 40 int
	nbStreams uint32       // 44 unsigned int
	streams  unsafe.Pointer // 48 AVStream**
}

// avStream 镜像 AVStream 前部（avformat.h:770）。
type avStream struct {
	avClass   unsafe.Pointer // 0  const AVClass*
	index     int32          // 8  int
	id        int32          // 12 int
	codecpar unsafe.Pointer // 16 AVCodecParameters*
	privData  unsafe.Pointer // 24 void*
	tbNum     int32          // 32 AVRational.num
	tbDen     int32          // 36 AVRational.den
	startTime int64          // 40 int64_t
}

// avCodecParameters 镜像 AVCodecParameters 最前部（codec_par.h:53）。
// 只需读 codec_type 判断轨类型；参数整体复制由库内 avcodec_parameters_copy 完成。
type avCodecParameters struct {
	codecType int32 // 0 enum AVMediaType
}

// avioBufferSize 自定义 AVIO 写出缓冲大小（字节）。库通过 write_packet 回调
// 把缓冲灌满后回调一次；缓冲由 Go 侧分配并保活，生命周期跟随 Muxer。
const avioBufferSize = 32 * 1024

// fMP4 封装选项：分片 + 空 moov，使 write_header 先产出可起播的 init 段，
// 之后各 moof 分片顺序流出，适配形态二的顺序流式回吐。
const muxerMovFlags = "frag_keyframe+empty_moov+default_base_moof"

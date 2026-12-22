package vff

import (
	"fmt"
	"io"
	"runtime"
	"unsafe"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// Muxer 是输出封装会话：把 Demuxer 读出的明文压缩包，经 libavformat muxer
// 重新封装成 fMP4 字节流，写出字节通过自定义 AVIO 回调落到 Go 侧 io.Writer。
//
// 路线甲（库内重组装）：解密、参数复制、时间基换算、分片封装全部在库内完成；
// Go 只做流映射、回调接线与生命周期管理，不拼接容器盒、不镜像 codecpar 内部字段。
//
// 同一 Muxer 的写包/关闭必须串行调用。
type Muxer struct {
	b *binding.Lib

	outCtx uintptr // AVFormatContext*（输出）
	pb     uintptr // AVIOContext*（自定义写出）

	avioBuf []byte // AVIO 固定缓冲，指针随结构保活
	writer  io.Writer

	cbRef  any      // 保活 syscall 回调引用，防止被 GC 回收
	writeCb uintptr  // write_packet 回调函数指针

	inStreams  []uintptr // 输入 AVStream*（按输入流号）
	outStreams []uintptr // 输出 AVStream*（按输出流号）
	mapping    []int     // 输入流号 -> 输出流号；-1 表示丢弃

	// outPos 已写出到输出流的累计字节水位，供锚点表记输出偏移。
	outPos int64
	// anchors 可空：关键帧锚点记账；未挂时 remux 不记录对照表。
	anchors *anchorTable

	// baseTs 按输出轨号记录该轨首包的基准时间戳（输出流 time_base 单位）；
	// -1 表示该轨尚未收到首包。后续包 pts/dts 减去基准，使本请求输出流媒体时间轴
	// 从 0 起，seek 后不再携带源侧绝对时间，对齐前端 vff 的本地时间模型。
	baseTs []int64

	// movFlags 注入给 mp4 muxer 的 movflags 私有选项。落盘与直喂兜底都走 fMP4 分片：
	// 直喂沿用 binding.MovFlags（frag_keyframe+empty_moov+default_base_moof）；落盘去掉
	// empty_moov，init 段写正常 moov。空串表示 muxer 默认渐进口径（moov 尾部回填，要求
	// 输出 AVIO 可 seek，当前自定义 AVIO 不支持，仅作选项保留、暂不使用）。
	movFlags string
	// normalizeTS 是否把每轨时间戳平移到从 0 起。落盘完整文件保留包内原始 PTS/DTS，
	// 不再归零；直喂兜底通路仍按本地时间模型归零。
	normalizeTS bool

	closed bool
}

// MuxerOption 封装器可选配置。
type MuxerOption func(*Muxer)

// WithMovFlags 覆盖 movflags 私有选项；空串表示用 muxer 默认渐进口径。
func WithMovFlags(flags string) MuxerOption {
	return func(m *Muxer) { m.movFlags = flags }
}

// WithNormalizeTS 开关每轨时间戳归零平移；默认开启（直喂本地时间模型）。
func WithNormalizeTS(n bool) MuxerOption {
	return func(m *Muxer) { m.normalizeTS = n }
}

// NewMuxer 基于已打开的 Demuxer 构建输出封装器：复制输入视频/音频轨为 fMP4，
// 封装字节经 AVIO 回调写入 w。调用方用完必须 Close。选项默认 fMP4 分片口径 + 时间戳归零。
func NewMuxer(dem *binding.Demuxer, w io.Writer, opts ...MuxerOption) (*Muxer, error) {
	b := dem.Lib()
	inCtx := (*binding.AvFormatContext)(unsafe.Pointer(dem.Ctx()))

	formatName := append([]byte("mp4"), 0)
	outCtx, err := b.AllocOutputContext2(&formatName[0])
	runtime.KeepAlive(formatName)
	if err != nil {
		return nil, err
	}

	m := &Muxer{
		b:           b,
		outCtx:      uintptr(outCtx),
		writer:      w,
		mapping:     make([]int, inCtx.NbStreams),
		inStreams:   make([]uintptr, inCtx.NbStreams),
		movFlags:    binding.MovFlags,
		normalizeTS: true,
	}
	for _, opt := range opts {
		opt(m)
	}

	// 遍历输入流，仅复制视频/音频轨（字幕等丢弃），参照官方 remux.c。
	for i := uint32(0); i < inCtx.NbStreams; i++ {
		inSt := inputStreamAt(inCtx, i)
		if inSt == nil || inSt.Codecpar == nil {
			m.mapping[i] = -1
			continue
		}
		cp := (*binding.AvCodecParameters)(unsafe.Pointer(inSt.Codecpar))
		if cp.CodecType != binding.MediaTypeVideo && cp.CodecType != binding.MediaTypeAudio {
			m.mapping[i] = -1
			continue
		}

		outSt := b.NewStream(m.outCtx)
		if outSt == nil {
			m.close()
			return nil, fmt.Errorf("avformat_new_stream failed for input stream %d", i)
		}
		outS := (*binding.AvStream)(outSt)
		if ret := b.ParametersCopy(uintptr(outS.Codecpar), uintptr(inSt.Codecpar)); ret < 0 {
			m.close()
			return nil, fmt.Errorf("avcodec_parameters_copy: ffmpeg code %d", ret)
		}

		m.inStreams[i] = uintptr(unsafe.Pointer(inSt))
		m.mapping[i] = len(m.outStreams)
		m.outStreams = append(m.outStreams, uintptr(outSt))
	}

	if len(m.outStreams) == 0 {
		m.close()
		return nil, fmt.Errorf("vff: no video/audio stream to remux")
	}

	// 每轨基准时间戳初始化为未记录（-1）。
	m.baseTs = make([]int64, len(m.outStreams))
	for i := range m.baseTs {
		m.baseTs[i] = -1
	}

	// 自定义写出 AVIO：Go 固定缓冲 + write_packet 回调直写 w，不落盘。
	m.avioBuf = make([]byte, binding.AVIOBufferSize)
	cb, ref := binding.NewWritePacketCallback(m.onWritePacket)
	m.writeCb = cb
	m.cbRef = ref
	m.pb = uintptr(b.AvioAlloc(
		uintptr(unsafe.Pointer(&m.avioBuf[0])),
		binding.AVIOBufferSize, 1,
		uintptr(unsafe.Pointer(m)),
		cb,
	))
	if m.pb == 0 {
		m.close()
		return nil, fmt.Errorf("avio_alloc_context failed")
	}
	(*binding.AvFormatContext)(unsafe.Pointer(m.outCtx)).PB = unsafe.Pointer(m.pb)

	// fMP4 分片封装选项（empty_moov + 按关键帧分片），适配顺序流式回吐。
	if err := m.writeHeader(); err != nil {
		m.close()
		return nil, err
	}
	return m, nil
}

// writeHeader 注入 movflags 私有选项并写封装头（init 段）。movFlags 为空时不注入，
// 采用 mp4 muxer 默认渐进口径（当前落盘/直喂均不使用该口径）。
func (m *Muxer) writeHeader() error {
	var opts uintptr
	if m.movFlags != "" {
		movKey := append([]byte("movflags"), 0)
		movVal := append([]byte(m.movFlags), 0)
		if ret := m.b.DictSet(uintptr(unsafe.Pointer(&opts)), &movKey[0], &movVal[0], 0); ret < 0 {
			return fmt.Errorf("av_dict_set movflags: ffmpeg code %d", ret)
		}
		defer m.b.DictFree(uintptr(unsafe.Pointer(&opts)))
		runtime.KeepAlive(movKey)
		runtime.KeepAlive(movVal)
	}

	if ret := m.b.WriteHeader(m.outCtx, uintptr(unsafe.Pointer(&opts))); ret < 0 {
		return fmt.Errorf("avformat_write_header: ffmpeg code %d", ret)
	}
	return nil
}

// WriteRawPacket 喂一包给 muxer。pkt 为 read_frame 复用的库内 AVPacket*；
// interleaved_write_frame 接管包内容并复位 packet，调用方无需再 unref。
// 被丢弃轨（字幕等）返回 nil，由调用方负责 unref。
func (m *Muxer) WriteRawPacket(pkt uintptr, inIdx int) error {
	if inIdx < 0 || inIdx >= len(m.mapping) {
		return nil
	}
	outIdx := m.mapping[inIdx]
	if outIdx < 0 {
		return nil
	}

	p := (*binding.AvPacket)(unsafe.Pointer(pkt))
	inSt := (*binding.AvStream)(unsafe.Pointer(m.inStreams[inIdx]))
	outSt := (*binding.AvStream)(unsafe.Pointer(m.outStreams[outIdx]))

	p.StreamIndex = int32(outIdx)
	if inSt != nil && outSt != nil {
		srcNum, srcDen := normTB(inSt.TBNum, inSt.TBDen)
		dstNum, dstDen := normTB(outSt.TBNum, outSt.TBDen)
		m.b.PacketRescaleTS(pkt, srcNum, srcDen, dstNum, dstDen)
	}
	// 时间戳归零：直喂本地时间模型以本轨首包为基准平移到 0 起；落盘完整文件保留
	// 包内原始 PTS/DTS，不再平移。
	if m.normalizeTS {
		m.normalizeTimestamps(p, outIdx)
	}
	p.Pos = -1

	if ret := m.b.InterleavedWriteFrame(m.outCtx, pkt); ret < 0 {
		return fmt.Errorf("av_interleaved_write_frame: ffmpeg code %d", ret)
	}
	return nil
}

// normalizeTimestamps 把每条输出轨的时间轴平移到从 0 起：首包时间戳作为该轨基准，
// 后续包 pts/dts 减去基准。seek 后源侧首包往往是某个绝对时间（如 22.9s），若原样
// 喂给 <video>，浏览器会把媒体起点认成该绝对时间，与元素 currentTime（从 0 起）对不上
// 而卡在低 readyState。平移后每条新流本地时间从近 0 开始，全局位置由前端 offsetSec
// 补偿。基准按轨独立记录，保留包内 pts-dts 相对差；NOPTS/缺失时间戳的包保持不动。
//
// 必须在 packetRescaleTS 换算到输出流 time_base 之后调用，基准与差值同一时间基。
func (m *Muxer) normalizeTimestamps(p *binding.AvPacket, outIdx int) {
	if outIdx < 0 || outIdx >= len(m.baseTs) {
		return
	}
	if m.baseTs[outIdx] < 0 {
		// 首包：优先 dts（解码时间轴是 fragment baseMediaDecodeTime 的依据），
		// dts 缺失再退回 pts；两者都缺则不记基准、也不平移。
		base := p.DTS
		if base == binding.NoptsValue || base < 0 {
			base = p.PTS
		}
		if base == binding.NoptsValue || base < 0 {
			return
		}
		m.baseTs[outIdx] = base
	}
	base := m.baseTs[outIdx]
	if p.PTS != binding.NoptsValue && p.PTS >= 0 {
		p.PTS -= base
	}
	if p.DTS != binding.NoptsValue && p.DTS >= 0 {
		p.DTS -= base
	}
}

// onWritePacket 是 AVIO write_packet 回调：把库缓冲内的字节拷贝到 Go writer。
// 返回写入字节数；写失败返回负的 ffmpeg 错误码。
func (m *Muxer) onWritePacket(_, buf uintptr, size int) uintptr {
	if size <= 0 {
		return 0
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(buf)), size)
	if _, err := m.writer.Write(b); err != nil {
		// 低 32 位按 -1（AVERROR 占位）回传给库，通知写出失败。
		errCode := int32(-1)
		return uintptr(errCode)
	}
	m.outPos += int64(size)
	return uintptr(size)
}

// OutPos 返回已写出输出流的累计字节水位（供锚点记账）。
func (m *Muxer) OutPos() int64 { return m.outPos }

// Close 写封装尾并释放上下文/AVIO；可重复调用。
func (m *Muxer) Close() {
	if m.closed {
		return
	}
	m.closed = true
	if m.outCtx != 0 {
		m.b.WriteTrailer(m.outCtx)
		m.b.FreeContext(m.outCtx)
		m.outCtx = 0
	}
	if m.pb != 0 {
		m.b.AvioContextFree(uintptr(unsafe.Pointer(&m.pb)))
		m.pb = 0
	}
	m.cbRef = nil
}

// close 失败路径的内部清理：不写 trailer，只释放已分配资源。
func (m *Muxer) close() {
	if m.outCtx != 0 {
		m.b.FreeContext(m.outCtx)
		m.outCtx = 0
	}
	if m.pb != 0 {
		m.b.AvioContextFree(uintptr(unsafe.Pointer(&m.pb)))
		m.pb = 0
	}
	m.cbRef = nil
}

// inputStreamAt 从 AVFormatContext.streams 指针数组取第 i 条流。
func inputStreamAt(ctx *binding.AvFormatContext, i uint32) *binding.AvStream {
	if ctx.Streams == nil || i >= ctx.NbStreams {
		return nil
	}
	arr := (*[1 << 20]unsafe.Pointer)(ctx.Streams)
	p := arr[i]
	if p == nil {
		return nil
	}
	return (*binding.AvStream)(p)
}

// normTB 归一化时间基：分母非正回落为 1，避免 rescale 除零。
func normTB(num, den int32) (int, int) {
	d := int(den)
	if d <= 0 {
		d = 1
	}
	n := int(num)
	if n <= 0 {
		n = 1
	}
	return n, d
}

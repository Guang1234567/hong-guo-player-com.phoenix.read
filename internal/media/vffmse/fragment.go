package vffmse

import (
	"bytes"
	"fmt"
	"runtime"
	"unsafe"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// FragmentMuxer 是 vffmse 的库内 fMP4 封装会话：把 Demuxer 读出的明文压缩包经
// libavformat muxer 重新封装，写出字节落到 Go 侧内存缓冲，再按顶层盒边界剥离成
// init 段（ftyp+moov）或 media segment（moof+mdat）。
//
// 与 vff 连续流 Muxer 的区别：vff 直写 http.ResponseWriter 并回填可寻址字节流；
// vffmse 不做对外字节寻址，只产出 MSE 可 append 的 init / 分片字节。
//
// 同一会话的写包/关闭必须串行调用。
type FragmentMuxer struct {
	b *binding.Lib

	outCtx uintptr // AVFormatContext*（输出）
	pb     uintptr // AVIOContext*（自定义写出）

	avioBuf []byte       // AVIO 固定缓冲，指针随结构保活
	out     *bytes.Buffer // 封装字节累计落内存

	cbRef   any     // 保活 syscall 回调引用，防止被 GC 回收
	writeCb uintptr // write_packet 回调函数指针

	inStreams  []uintptr // 输入 AVStream*（按输入流号）
	outStreams []uintptr // 输出 AVStream*（按输出流号）
	mapping    []int     // 输入流号 -> 输出流号；-1 表示丢弃

	// baseTs 按输出轨号记录该轨首包基准时间戳（输出流 time_base 单位）；
	// -1 表示该轨尚未收到首包。后续包 pts/dts 减基准，使本段流媒体时间从 0 起。
	baseTs []int64

	closed bool
}

// NewFragmentMuxer 基于已打开的 Demuxer 构建封装器：复制输入视频/音频轨为 fMP4，
// 封装字节写入内存缓冲。调用方用完必须 Close。
func NewFragmentMuxer(dem *binding.Demuxer) (*FragmentMuxer, error) {
	b := dem.Lib()
	inCtx := (*binding.AvFormatContext)(unsafe.Pointer(dem.Ctx()))

	formatName := append([]byte("mp4"), 0)
	outCtx, err := b.AllocOutputContext2(&formatName[0])
	runtime.KeepAlive(formatName)
	if err != nil {
		return nil, err
	}

	m := &FragmentMuxer{
		b:         b,
		outCtx:    uintptr(outCtx),
		out:       &bytes.Buffer{},
		mapping:   make([]int, inCtx.NbStreams),
		inStreams: make([]uintptr, inCtx.NbStreams),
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
		return nil, fmt.Errorf("vffmse: no video/audio stream to fragment")
	}

	m.baseTs = make([]int64, len(m.outStreams))
	for i := range m.baseTs {
		m.baseTs[i] = -1
	}

	// 自定义写出 AVIO：Go 固定缓冲 + write_packet 回调直写内存缓冲，不落盘。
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

	if err := m.writeHeader(); err != nil {
		m.close()
		return nil, err
	}
	return m, nil
}

// writeHeader 注入 movflags 私有选项并写封装头（init 段）。
func (m *FragmentMuxer) writeHeader() error {
	var opts uintptr
	movKey := append([]byte("movflags"), 0)
	movVal := append([]byte(binding.MovFlags), 0)
	if ret := m.b.DictSet(uintptr(unsafe.Pointer(&opts)), &movKey[0], &movVal[0], 0); ret < 0 {
		return fmt.Errorf("av_dict_set movflags: ffmpeg code %d", ret)
	}
	defer m.b.DictFree(uintptr(unsafe.Pointer(&opts)))
	runtime.KeepAlive(movKey)
	runtime.KeepAlive(movVal)

	if ret := m.b.WriteHeader(m.outCtx, uintptr(unsafe.Pointer(&opts))); ret < 0 {
		return fmt.Errorf("avformat_write_header: ffmpeg code %d", ret)
	}
	return nil
}

// WriteRawPacket 喂一包给 muxer。pkt 为 read_frame 复用的库内 AVPacket*；
// interleaved_write_frame 接管包内容并复位 packet，调用方无需再 unref。
// 被丢弃轨（字幕等）返回 nil，由调用方负责 unref。
func (m *FragmentMuxer) WriteRawPacket(pkt uintptr, inIdx int) error {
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
	m.normalizeTimestamps(p, outIdx)
	p.Pos = -1

	if ret := m.b.InterleavedWriteFrame(m.outCtx, pkt); ret < 0 {
		return fmt.Errorf("av_interleaved_write_frame: ffmpeg code %d", ret)
	}
	return nil
}

// normalizeTimestamps 把每条输出轨的时间轴平移到从 0 起：首包时间戳作为该轨基准，
// 后续包 pts/dts 减去基准。库内 fMP4 分片以首包为 fragment 基准写 tfdt（baseMediaDecodeTime
// 归 0），全局位置由前端按 X-Seg-Start-Dts-Sec 设 timestampOffset 对齐；基准按轨独立记录，
// 保留包内 pts-dts 相对差；NOPTS/缺失时间戳的包保持不动。须在 rescale 到输出流 time_base 后调用。
func (m *FragmentMuxer) normalizeTimestamps(p *binding.AvPacket, outIdx int) {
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

// onWritePacket 是 AVIO write_packet 回调：把库缓冲内的字节拷贝到 Go 内存缓冲。
// 返回写入字节数；写失败返回负的 ffmpeg 错误码。
func (m *FragmentMuxer) onWritePacket(_, buf uintptr, size int) uintptr {
	if size <= 0 {
		return 0
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(buf)), size)
	if _, err := m.out.Write(b); err != nil {
		// 低 32 位按 -1（AVERROR 占位）回传给库，通知写出失败。
		code := int32(-1)
		return uintptr(code)
	}
	return uintptr(size)
}

// Bytes 返回截至目前累计的全部封装字节（含 header / frag / 尾部盒）。
func (m *FragmentMuxer) Bytes() []byte { return m.out.Bytes() }

// InitBytes 从缓冲剥离 ftyp + moov，作为 fMP4 init 段返回。须在喂包前取。
func (m *FragmentMuxer) InitBytes() []byte {
	return collectBoxes(m.Bytes(), "ftyp", "moov")
}

// FragBytes 从缓冲剥离 moof + mdat，作为 media segment 返回（可含多个 moof）；
// ftyp/moov/mfra 不纳入。
func (m *FragmentMuxer) FragBytes() []byte {
	return collectBoxes(m.Bytes(), "moof", "mdat")
}

// Close 写封装尾并释放上下文/AVIO；可重复调用。
func (m *FragmentMuxer) Close() {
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
func (m *FragmentMuxer) close() {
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

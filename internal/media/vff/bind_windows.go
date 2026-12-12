//go:build windows

package vff

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// ffmpeg 9.1.0 的库主版本号（dll 文件名后缀）。升级 ffmpeg 大版本时一并核对。
const (
	avformatDLL = "avformat-63.dll"
	avcodecDLL  = "avcodec-63.dll"
	avutilDLL   = "avutil-61.dll"
)

// procSet 集中持有懒加载的三个库与导出函数原语。
// 不解码像素：avcodec 仅用于 AVPacket 生命周期管理。
type procSet struct {
	format *windows.LazyDLL
	codec  *windows.LazyDLL
	util   *windows.LazyDLL

	// libavformat
	avformatVersion        *windows.LazyProc
	avformatOpenInput      *windows.LazyProc
	avformatFindStreamInfo *windows.LazyProc
	avformatCloseInput     *windows.LazyProc
	avReadFrame            *windows.LazyProc
	avSeekFrame            *windows.LazyProc
	avformatFlush          *windows.LazyProc
	avFindBestStream       *windows.LazyProc

	// libavformat（输出封装 / muxer）
	allocOutputContext2Proc *windows.LazyProc
	newStreamProc           *windows.LazyProc
	writeHeaderProc         *windows.LazyProc
	interleavedWriteFrameProc *windows.LazyProc
	writeTrailerProc        *windows.LazyProc
	freeContextProc         *windows.LazyProc
	avioAllocContextProc    *windows.LazyProc
	avioContextFreeProc     *windows.LazyProc

	// libavcodec（packet 生命周期）
	avPacketAlloc  *windows.LazyProc
	avPacketFree   *windows.LazyProc
	avPacketUnref  *windows.LazyProc
	// libavcodec（输出通路）
	parametersCopyProc  *windows.LazyProc
	packetRescaleTSProc *windows.LazyProc

	// libavutil
	avDictSet  *windows.LazyProc
	avDictFree *windows.LazyProc
}

var (
	bindOnce sync.Once
	bindSet  *procSet
	bindErr  error
)

// loadBinding 懒加载 ffmpeg 库并解析所需符号；dllDir 为 ffmpeg dll 所在目录
// （通常由 ffmpeg.exe 所在目录推导），为空则按系统搜索路径加载。
// 多次调用只加载一次，返回同一套 procSet。
func loadBinding(dllDir string) (*procSet, error) {
	bindOnce.Do(func() {
		bindSet, bindErr = initBinding(dllDir)
	})
	return bindSet, bindErr
}

func initBinding(dllDir string) (*procSet, error) {
	// LoadLibrary 全路径默认不会把 dll 所在目录纳入依赖搜索：avformat 依赖的
	// avcodec/avutil/swscale/swresample 等同目录库会因搜不到而报 Win32 126。
	// 先把该目录加入进程 DLL 搜索路径（bindOnce 内全局只设一次）。
	if dllDir != "" {
		_ = windows.SetDllDirectory(dllDir)
	}
	open := func(name string) (*windows.LazyDLL, error) {
		if dllDir != "" {
			full := filepath.Join(dllDir, name)
			if _, err := os.Stat(full); err == nil {
				return windows.NewLazyDLL(full), nil
			}
		}
		// 回退：裸文件名交给系统 DLL 搜索路径（PATH / 已加载依赖目录）。
		return windows.NewLazyDLL(name), nil
	}

	util, err := open(avutilDLL)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", avutilDLL, err)
	}
	codec, err := open(avcodecDLL)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", avcodecDLL, err)
	}
	format, err := open(avformatDLL)
	if err != nil {
		return nil, fmt.Errorf("load %s: %w", avformatDLL, err)
	}

	// 显式触发加载，尽早暴露缺失 dll / 依赖链问题。
	for _, d := range []*windows.LazyDLL{util, codec, format} {
		if err := d.Load(); err != nil {
			return nil, err
		}
	}

	s := &procSet{format: format, codec: codec, util: util}
	resolve := func(d *windows.LazyDLL, sym string) (*windows.LazyProc, error) {
		proc := d.NewProc(sym)
		if err := proc.Find(); err != nil {
			return nil, fmt.Errorf("symbol %s not found: %w", sym, err)
		}
		return proc, nil
	}

	steps := []struct {
		dll *windows.LazyDLL
		sym string
		out **windows.LazyProc
	}{
		{format, "avformat_version", &s.avformatVersion},
		{format, "avformat_open_input", &s.avformatOpenInput},
		{format, "avformat_find_stream_info", &s.avformatFindStreamInfo},
		{format, "avformat_close_input", &s.avformatCloseInput},
		{format, "av_read_frame", &s.avReadFrame},
		{format, "av_seek_frame", &s.avSeekFrame},
		{format, "avformat_flush", &s.avformatFlush},
		{format, "av_find_best_stream", &s.avFindBestStream},
		{format, "avformat_alloc_output_context2", &s.allocOutputContext2Proc},
		{format, "avformat_new_stream", &s.newStreamProc},
		{format, "avformat_write_header", &s.writeHeaderProc},
		{format, "av_interleaved_write_frame", &s.interleavedWriteFrameProc},
		{format, "av_write_trailer", &s.writeTrailerProc},
		{format, "avformat_free_context", &s.freeContextProc},
		{format, "avio_alloc_context", &s.avioAllocContextProc},
		{format, "avio_context_free", &s.avioContextFreeProc},
		{codec, "av_packet_alloc", &s.avPacketAlloc},
		{codec, "av_packet_free", &s.avPacketFree},
		{codec, "av_packet_unref", &s.avPacketUnref},
		{codec, "avcodec_parameters_copy", &s.parametersCopyProc},
		{codec, "av_packet_rescale_ts", &s.packetRescaleTSProc},
		{util, "av_dict_set", &s.avDictSet},
		{util, "av_dict_free", &s.avDictFree},
	}
	for _, st := range steps {
		p, err := resolve(st.dll, st.sym)
		if err != nil {
			return nil, err
		}
		*st.out = p
	}
	return s, nil
}

// available 返回绑定是否就绪。
func (s *procSet) available() bool { return s != nil && s.avReadFrame != nil }

// version 调用 avformat_version，返回编码后的版本号（0xXXYYZZ）。
func (s *procSet) version() uint {
	r, _, _ := s.avformatVersion.Call()
	return uint(r)
}

// --- libavformat 原语（C ABI 薄封装）---

// openInput 打开输入，返回 AVFormatContext 句柄。
// url 为 UTF-8 C 字符串指针；opts 为 AVDictionary**（demuxer 私有选项，可为 0）。
// 返回指针位于 C 堆，不受 Go GC 移动；在 syscall 边界即时转为 Pointer 保存。
func (s *procSet) openInput(url *byte, opts uintptr) (unsafe.Pointer, error) {
	var ctx uintptr
	ret, _, _ := s.avformatOpenInput.Call(
		uintptr(unsafe.Pointer(&ctx)),
		uintptr(unsafe.Pointer(url)),
		0, // AVInputFormat* fmt：自动探测
		opts,
	)
	if err := cErr(ret, "avformat_open_input"); err != nil {
		return nil, err
	}
	return unsafe.Pointer(ctx), nil
}

func (s *procSet) findStreamInfo(ctx uintptr) error {
	ret, _, _ := s.avformatFindStreamInfo.Call(ctx, 0)
	return cErr(ret, "avformat_find_stream_info")
}

// readFrame 读下一帧；返回 ffmpeg 码（>=0 成功，AVERROR_EOF 为结尾）。
func (s *procSet) readFrame(ctx, pkt uintptr) int {
	ret, _, _ := s.avReadFrame.Call(ctx, pkt)
	return int(int32(ret))
}

// seek 定位到指定流的时间戳；flags 见 AVSEEK_FLAG_*。
func (s *procSet) seek(ctx uintptr, streamIndex int, ts int64, flags int) int {
	ret, _, _ := s.avSeekFrame.Call(ctx, uintptr(streamIndex), uintptr(ts), uintptr(flags))
	return int(int32(ret))
}

func (s *procSet) flush(ctx uintptr) {
	s.avformatFlush.Call(ctx)
}

// findBestStream 返回匹配 mediaType（mediaTypeVideo/mediaTypeAudio）的最佳流下标；
// 未找到返回错误。wanted_stream_nb=-1 表示自动选择，decoder_ret 传 nil。
func (s *procSet) findBestStream(ctx uintptr, mediaType int) (int, error) {
	wanted := -1 // 自动选择流编号；-1 需经变量转 uintptr，避免常量溢出
	ret, _, _ := s.avFindBestStream.Call(
		ctx,
		uintptr(mediaType),
		uintptr(wanted),
		0, // related_stream
		0, // decoder_ret：nil
		0, // flags
	)
	code := int(int32(ret))
	if code < 0 {
		return -1, cErr(ret, "av_find_best_stream")
	}
	return code, nil
}

// closeInput 关闭并释放上下文；入参为句柄指针。
func (s *procSet) closeInput(ctxPtr uintptr) {
	s.avformatCloseInput.Call(ctxPtr)
}

// --- libavformat 输出封装原语（muxer）---

// allocOutputContext2 建输出上下文；formatName 为 C 字符串指针（容器名 "mp4"），
// oformat 与 filename 传 0，由库按 format_name 自动探测。返回 C 堆句柄。
func (s *procSet) allocOutputContext2(formatName *byte) (unsafe.Pointer, error) {
	var ctx uintptr
	ret, _, _ := s.allocOutputContext2Proc.Call(
		uintptr(unsafe.Pointer(&ctx)),
		0, // const AVOutputFormat* oformat：自动探测
		uintptr(unsafe.Pointer(formatName)),
		0, // const char* filename：自定义 AVIO，不落盘
	)
	if err := cErr(ret, "avformat_alloc_output_context2"); err != nil {
		return nil, err
	}
	return unsafe.Pointer(ctx), nil
}

// newStream 在输出上下文中新建一条流；c 传 0（不绑定编码器，仅复用输入参数）。
func (s *procSet) newStream(ctx uintptr) unsafe.Pointer {
	r, _, _ := s.newStreamProc.Call(ctx, 0)
	return unsafe.Pointer(r)
}

// parametersCopy 把输入流参数复制到输出流 codecpar；返回 ffmpeg 码（>=0 成功）。
func (s *procSet) parametersCopy(dst, src uintptr) int {
	ret, _, _ := s.parametersCopyProc.Call(dst, src)
	return int(int32(ret))
}

// writeHeader 写封装头；opts 为 AVDictionary**（movflags 等私有选项，可为 0）。
func (s *procSet) writeHeader(ctx uintptr, opts uintptr) int {
	ret, _, _ := s.writeHeaderProc.Call(ctx, opts)
	return int(int32(ret))
}

// interleavedWriteFrame 交错写入一包；库接管包内容并复位 packet。
func (s *procSet) interleavedWriteFrame(ctx, pkt uintptr) int {
	ret, _, _ := s.interleavedWriteFrameProc.Call(ctx, pkt)
	return int(int32(ret))
}

// writeTrailer 写封装尾，须在成功 write_header 之后调用一次。
func (s *procSet) writeTrailer(ctx uintptr) int {
	ret, _, _ := s.writeTrailerProc.Call(ctx)
	return int(int32(ret))
}

// freeContext 释放输出上下文及其流/参数。
func (s *procSet) freeContext(ctx uintptr) {
	s.freeContextProc.Call(ctx)
}

// avioAlloc 注册自定义写出 AVIO；buffer 为 Go 侧固定缓冲，writeFlag=1 只写，
// read/seek 回调传 0。writeCb 为 write_packet 回调函数指针（syscall.NewCallback 生成）。
func (s *procSet) avioAlloc(buffer uintptr, size, writeFlag int, opaque, writeCb uintptr) unsafe.Pointer {
	r, _, _ := s.avioAllocContextProc.Call(
		buffer,
		uintptr(size),
		uintptr(writeFlag),
		opaque,
		0, // read_packet
		writeCb,
		0, // seek
	)
	return unsafe.Pointer(r)
}

// avioContextFree 释放 AVIO 上下文；入参为句柄指针。
func (s *procSet) avioContextFree(pbPtr uintptr) {
	s.avioContextFreeProc.Call(pbPtr)
}

// packetRescaleTS 把包时间戳从 src 时间基换算到 dst 时间基。
// AVRational{num,den} 为 8 字节结构体按值传递，各占一个寄存器：低 32 位 num、
// 高 32 位 den；不能把 num/den 拆成两个独立参数，否则会打乱调用约定并破坏 packet。
func (s *procSet) packetRescaleTS(pkt uintptr, srcNum, srcDen, dstNum, dstDen int) {
	src := uintptr(srcNum) | uintptr(srcDen)<<32
	dst := uintptr(dstNum) | uintptr(dstDen)<<32
	s.packetRescaleTSProc.Call(pkt, src, dst)
}

// --- libavcodec packet 生命周期原语 ---

// packetAlloc 分配一个 AVPacket；指针位于 C 堆，由 packetFree 释放。
func (s *procSet) packetAlloc() unsafe.Pointer {
	r, _, _ := s.avPacketAlloc.Call()
	return unsafe.Pointer(r)
}

func (s *procSet) packetFree(pktPtr uintptr) {
	s.avPacketFree.Call(pktPtr)
}

func (s *procSet) packetUnref(pkt uintptr) {
	s.avPacketUnref.Call(pkt)
}

// --- libavutil dictionary 原语 ---

// dictSet 向字典写入键值；dictPtr 为 AVDictionary** 地址，flags 传 0。
func (s *procSet) dictSet(dictPtr uintptr, ckey, cval *byte, flags int) int {
	ret, _, _ := s.avDictSet.Call(dictPtr, uintptr(unsafe.Pointer(ckey)), uintptr(unsafe.Pointer(cval)), uintptr(flags))
	return int(int32(ret))
}

// dictFree 释放字典；dictPtr 为 AVDictionary** 地址。
func (s *procSet) dictFree(dictPtr uintptr) {
	s.avDictFree.Call(dictPtr)
}

// newWritePacketCallback 注册 AVIO write_packet 回调；返回函数指针与必须保活的
// 引用（引用被回收后回调指针失效）。签名对齐 avio_alloc_context 的
// write_packet(void *opaque, const uint8_t *buf, int buf_size)。
func newWritePacketCallback(fn func(opaque, buf uintptr, size int) uintptr) (uintptr, any) {
	return windows.NewCallback(fn), fn
}

// dllDirFromExe 从 ffmpeg.exe 路径推导同目录的 dll 目录；取不到返回空串。
func dllDirFromExe(exePath string) string {
	if exePath == "" {
		return ""
	}
	if abs, err := filepath.Abs(exePath); err == nil {
		return filepath.Dir(abs)
	}
	return ""
}

// cErr 把 ffmpeg 负整数错误码包装成 Go 错误；ret>=0 时返回 nil。
func cErr(ret uintptr, msg string) error {
	code := int(int32(ret))
	if code >= 0 {
		return nil
	}
	return fmt.Errorf("%s: ffmpeg code %d", msg, code)
}

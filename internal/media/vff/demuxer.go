package vff

import (
	"fmt"
	"io"
	"runtime"
	"unsafe"
)

// errUnsupported 当前平台未接入 ffmpeg 库绑定。
var errUnsupported = fmt.Errorf("vff: ffmpeg library binding is only supported on Windows")

// OpenConfig 打开输入的可选参数。
type OpenConfig struct {
	// KeyHex 为 CENC 默认解密 key（hex，16 字节）；空表示输入不加密。
	// 经 mov demuxer 私有选项 decryption_key 注入，库内完成解密。
	KeyHex string
}

// Demuxer 是一条已打开输入的解封装会话，对应一个 AVFormatContext。
// 同一 Demuxer 的读包/seek 必须串行调用；不同会话各自独立上下文。
type Demuxer struct {
	b      *procSet
	ctx    unsafe.Pointer // AVFormatContext*
	pkt    unsafe.Pointer // AVPacket*（alloc 一次，read_frame 复用，unref 后重用）
	url    string
	closed bool

	vIdx int // 视频流下标，-1 未查询/未找到
	aIdx int // 音频流下标，-1 未查询/未找到
}

// OpenDemuxer 加载绑定、打开输入并读取流信息。url 可为本地路径或 http(s) 地址。
func OpenDemuxer(dllDir, url string, cfg OpenConfig) (*Demuxer, error) {
	b, err := loadBinding(dllDir)
	if err != nil {
		return nil, err
	}
	if !b.available() {
		return nil, errUnsupported
	}

	// 构造 demuxer/协议选项字典；av_dict_set 回写不透明字典指针。
	// 库自带 OpenSSL 缺系统 CA 时 https 握手证书校验会失败（报 I/O error -5），
	// 桌面本机回源公开 CDN，关闭证书校验；解密 key 经 mov 私有选项注入。
	var dict uintptr
	var keepAlive [][]byte
	setOpt := func(key, val string) error {
		kbuf := append([]byte(key), 0)
		vbuf := append([]byte(val), 0)
		keepAlive = append(keepAlive, kbuf, vbuf)
		if ret := b.dictSet(uintptr(unsafe.Pointer(&dict)), &kbuf[0], &vbuf[0], 0); ret < 0 {
			return fmt.Errorf("av_dict_set %s: ffmpeg code %d", key, ret)
		}
		return nil
	}
	if err := setOpt("tls_verify", "0"); err != nil {
		return nil, err
	}
	// 回源韧性：ffmpeg 自带 http(s) 长连接在 CDN/中间网络断连后默认不重连、读阻塞到
	// 协议层超时。这里开自动重连、流式重连、限重连延迟，并设读写超时（微秒），避免
	// read_frame 干等到 I/O error；UA 与 Go 侧其他回源保持一致，避免被按默认 UA 拦。
	httpOpts := [][2]string{
		{"reconnect", "1"},
		{"reconnect_streamed", "1"},
		{"reconnect_delay_max", "5"},
		{"rw_timeout", "10000000"}, // 10s，微秒
		{"user_agent", "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36"},
	}
	for _, kv := range httpOpts {
		if err := setOpt(kv[0], kv[1]); err != nil {
			return nil, err
		}
	}
	if cfg.KeyHex != "" {
		if err := setOpt("decryption_key", cfg.KeyHex); err != nil {
			return nil, err
		}
	}
	defer func() {
		if dict != 0 {
			b.dictFree(uintptr(unsafe.Pointer(&dict)))
		}
	}()

	// C 字符串：UTF-8 末尾补 NUL，指针生命周期由 KeepAlive 保住。
	cbuf := append([]byte(url), 0)
	ctx, err := b.openInput(&cbuf[0], uintptr(unsafe.Pointer(&dict)))
	runtime.KeepAlive(cbuf)
	for _, kb := range keepAlive {
		runtime.KeepAlive(kb)
	}
	if err != nil {
		return nil, err
	}

	if err := b.findStreamInfo(uintptr(ctx)); err != nil {
		b.closeInput(uintptr(unsafe.Pointer(&ctx)))
		return nil, err
	}

	// 回源残缺（partial file / TLS 中断）时 find_stream_info 可能仍返回成功，但上下文
	// 流表为空。此时进 av_find_best_stream / av_read_frame 会解引用空指针触发原生
	// 访问违例（0xc0000005，Go 层无法 recover），故在进 DLL 前先判流数量。
	if (*avFormatContext)(unsafe.Pointer(ctx)).nbStreams == 0 {
		b.closeInput(uintptr(unsafe.Pointer(&ctx)))
		return nil, fmt.Errorf("vff: input has no streams (partial or truncated source)")
	}

	pkt := b.packetAlloc()
	if pkt == nil {
		b.closeInput(uintptr(unsafe.Pointer(&ctx)))
		return nil, fmt.Errorf("av_packet_alloc failed")
	}

	return &Demuxer{
		b:      b,
		ctx:    ctx,
		pkt:    pkt,
		url:    url,
		vIdx:   -1,
		aIdx:   -1,
	}, nil
}

// ReadPacket 读取下一个明文包；到结尾返回 io.EOF。
// 返回的 Packet.Data 已是拷贝，Unref 后仍可安全持有。
func (d *Demuxer) ReadPacket() (*Packet, error) {
	ret := d.b.readFrame(uintptr(d.ctx), uintptr(d.pkt))
	if ret < 0 {
		if int32(ret) == avErrorEOF {
			return nil, io.EOF
		}
		return nil, &fatalAvError{op: "av_read_frame", code: int32(ret)}
	}

	p := (*avPacket)(d.pkt)
	pkt := &Packet{
		StreamIndex: int(p.streamIndex),
		Size:        int(p.size),
		PTS:         p.pts,
		DTS:         p.dts,
		Duration:    p.duration,
		Pos:         p.pos,
		KeyFrame:    p.flags&avPktFlagKey != 0,
		TBNum:       int(p.tbNum),
		TBDen:       int(p.tbDen),
	}
	if p.data != nil && p.size > 0 {
		src := unsafe.Slice((*byte)(p.data), p.size)
		pkt.Data = make([]byte, p.size)
		copy(pkt.Data, src)
	}

	// 释放引用计数缓冲，保留 pkt 结构供下一次 read_frame 重用。
	d.b.packetUnref(uintptr(d.pkt))
	return pkt, nil
}

// VideoStreamIndex 返回库内视频流下标；无视频轨返回错误。
func (d *Demuxer) VideoStreamIndex() (int, error) { return d.bestStream(mediaTypeVideo, &d.vIdx) }

// AudioStreamIndex 返回库内音频流下标；无音频轨返回错误。
func (d *Demuxer) AudioStreamIndex() (int, error) { return d.bestStream(mediaTypeAudio, &d.aIdx) }

// bestStream 缓存按媒体类型选出的流下标。
func (d *Demuxer) bestStream(mediaType int, cache *int) (int, error) {
	if *cache >= 0 {
		return *cache, nil
	}
	// 双重保险：流表为空时不进 av_find_best_stream，避免库内解引用空流指针崩溃。
	if (*avFormatContext)(unsafe.Pointer(d.ctx)).nbStreams == 0 {
		return -1, fmt.Errorf("vff: no streams available")
	}
	idx, err := d.b.findBestStream(uintptr(d.ctx), mediaType)
	if err != nil {
		return -1, err
	}
	*cache = idx
	return idx, nil
}

// Seek 定位到指定流的时间戳（time_base 单位）；flags 见 AVSEEK_FLAG_*。
func (d *Demuxer) Seek(streamIndex int, ts int64, flags int) error {
	return d.seekRef(streamIndex, ts, flags)
}

// SeekBytes 按源文件字节偏移定位（AVSEEK_FLAG_BYTE 模式）。offset 为输入源文件
// 的字节位置，不是对外输出流的偏移；叠 BACKWARD 回退到不晚于该位置的关键帧。
// 仅当解封装器/协议支持字节 seek 时可用；不支持时库返回错误，由调用方回退。
func (d *Demuxer) SeekBytes(offset int64) error {
	return d.seekRef(-1, offset, avSeekByte|avSeekBackward)
}

// seekRef 调底层 av_seek_frame；streamIndex=-1 时由库选默认参考流，ts 按 AV_TIME_BASE。
func (d *Demuxer) seekRef(streamIndex int, ts int64, flags int) error {
	ret := d.b.seek(uintptr(d.ctx), streamIndex, ts, flags)
	if ret < 0 {
		return fmt.Errorf("av_seek_frame: ffmpeg code %d", ret)
	}
	return nil
}

// SeekSeconds 按秒定位到目标之前最近的关键帧。逻辑参照 mpv demux_seek_lavf：
// 参考流传 -1，时间戳换算成 AV_TIME_BASE 微秒，带 AVSEEK_FLAG_BACKWARD；若带 BACKWARD
// seek 失败（常见于落点在文件开头之前），去掉 BACKWARD 再试一次；成功后 flush 丢内部缓冲。
func (d *Demuxer) SeekSeconds(seconds float64) error {
	if seconds < 0 {
		seconds = 0
	}
	ts := int64(seconds * avTimeBase)
	if err := d.seekRef(-1, ts, avSeekBackward); err != nil {
		if err2 := d.seekRef(-1, ts, 0); err2 != nil {
			return err2
		}
	}
	d.Flush()
	return nil
}

// Flush 丢弃内部缓冲，seek 后调用。
func (d *Demuxer) Flush() { d.b.flush(uintptr(d.ctx)) }

// Close 释放 packet 与上下文；可重复调用。
func (d *Demuxer) Close() {
	if d.closed {
		return
	}
	d.closed = true
	if d.pkt != nil {
		d.b.packetFree(uintptr(unsafe.Pointer(&d.pkt)))
	}
	if d.ctx != nil {
		d.b.closeInput(uintptr(unsafe.Pointer(&d.ctx)))
	}
}

// URL 返回打开时的输入地址。
func (d *Demuxer) URL() string { return d.url }

// fatalAvError 库调用返回的非 EOF 致命错误，携带原始 ffmpeg 错误码，供上层记录并
// 判定是否需要丢弃、重建会话。EOF 由调用方单独识别，不包成致命错误。
type fatalAvError struct {
	op   string
	code int32
}

func (e *fatalAvError) Error() string {
	return fmt.Sprintf("%s: ffmpeg code %d", e.op, e.code)
}

// Code 返回原始 ffmpeg 错误码（AVERROR_*）。
func (e *fatalAvError) Code() int32 { return e.code }

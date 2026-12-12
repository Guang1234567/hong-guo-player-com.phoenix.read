//go:build !windows

package binding

import "unsafe"

// 非 Windows 平台：ffmpeg 库绑定不可用，全部原语返回不支持。
// 纯 Go 路线在这些平台照常工作，本绑定仅 Windows 接入 ffmpeg dll。

// Lib 非 Windows 占位，所有能力均不可用。
type Lib struct{}

// Load 非 Windows 返回 ErrUnsupported。
func Load(dllDir string) (*Lib, error) { return nil, ErrUnsupported }

func (s *Lib) Available() bool { return false }
func (s *Lib) Version() uint   { return 0 }

func (s *Lib) OpenInput(url *byte, opts uintptr) (unsafe.Pointer, error) {
	return nil, ErrUnsupported
}
func (s *Lib) FindStreamInfo(ctx uintptr) error { return ErrUnsupported }
func (s *Lib) ReadFrame(ctx, pkt uintptr) int  { return -1 }
func (s *Lib) Seek(ctx uintptr, streamIndex int, ts int64, flags int) int {
	return -1
}
func (s *Lib) Flush(ctx uintptr) {}
func (s *Lib) FindBestStream(ctx uintptr, mediaType int) (int, error) {
	return -1, ErrUnsupported
}
func (s *Lib) CloseInput(ctxPtr uintptr) {}

func (s *Lib) AllocOutputContext2(formatName *byte) (unsafe.Pointer, error) {
	return nil, ErrUnsupported
}
func (s *Lib) NewStream(ctx uintptr) unsafe.Pointer { return nil }
func (s *Lib) ParametersCopy(dst, src uintptr) int { return -1 }
func (s *Lib) WriteHeader(ctx uintptr, opts uintptr) int { return -1 }
func (s *Lib) InterleavedWriteFrame(ctx, pkt uintptr) int { return -1 }
func (s *Lib) WriteTrailer(ctx uintptr) int { return -1 }
func (s *Lib) FreeContext(ctx uintptr)       {}
func (s *Lib) AvioAlloc(buffer uintptr, size, writeFlag int, opaque, writeCb uintptr) unsafe.Pointer {
	return nil
}
func (s *Lib) AvioContextFree(pbPtr uintptr) {}

func (s *Lib) PacketRescaleTS(pkt uintptr, srcNum, srcDen, dstNum, dstDen int) {}
func (s *Lib) PacketAlloc() unsafe.Pointer                                      { return nil }
func (s *Lib) PacketFree(pktPtr uintptr)                                        {}
func (s *Lib) PacketUnref(pkt uintptr)                                         {}

func (s *Lib) DictSet(dictPtr uintptr, ckey, cval *byte, flags int) int {
	return -1
}
func (s *Lib) DictFree(dictPtr uintptr) {}

// DllDirFromExe 非 Windows 返回空串。
func DllDirFromExe(exePath string) string { return "" }

// NewWritePacketCallback 非 Windows 返回空回调。
func NewWritePacketCallback(fn func(opaque, buf uintptr, size int) uintptr) (uintptr, any) {
	return 0, nil
}

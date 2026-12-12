//go:build !windows

package vff

import "unsafe"

// 非 Windows 平台：vff 库绑定不可用，全部原语返回不支持。
// vmp4 纯 Go 路线在这些平台照常工作，vff 仅 Windows 接入 ffmpeg dll。

type procSet struct{}

func loadBinding(dllDir string) (*procSet, error) { return nil, errUnsupported }

func (s *procSet) available() bool { return false }

func (s *procSet) version() uint { return 0 }

func (s *procSet) openInput(url *byte, opts uintptr) (unsafe.Pointer, error) {
	return nil, errUnsupported
}

func (s *procSet) findStreamInfo(ctx uintptr) error { return errUnsupported }

func (s *procSet) readFrame(ctx, pkt uintptr) int { return -1 }

func (s *procSet) seek(ctx uintptr, streamIndex int, ts int64, flags int) int {
	return -1
}

func (s *procSet) flush(ctx uintptr) {}

func (s *procSet) findBestStream(ctx uintptr, mediaType int) (int, error) {
	return -1, errUnsupported
}

func (s *procSet) closeInput(ctxPtr uintptr) {}

func (s *procSet) allocOutputContext2(formatName *byte) (unsafe.Pointer, error) {
	return nil, errUnsupported
}

func (s *procSet) newStream(ctx uintptr) unsafe.Pointer { return nil }

func (s *procSet) parametersCopy(dst, src uintptr) int { return -1 }

func (s *procSet) writeHeader(ctx uintptr, opts uintptr) int { return -1 }

func (s *procSet) interleavedWriteFrame(ctx, pkt uintptr) int { return -1 }

func (s *procSet) writeTrailer(ctx uintptr) int { return -1 }

func (s *procSet) freeContext(ctx uintptr) {}

func (s *procSet) avioAlloc(buffer uintptr, size, writeFlag int, opaque, writeCb uintptr) unsafe.Pointer {
	return nil
}

func (s *procSet) avioContextFree(pbPtr uintptr) {}

func (s *procSet) packetRescaleTS(pkt uintptr, srcNum, srcDen, dstNum, dstDen int) {}

func (s *procSet) packetAlloc() unsafe.Pointer { return nil }

func (s *procSet) packetFree(pktPtr uintptr) {}

func (s *procSet) packetUnref(pkt uintptr) {}

func (s *procSet) dictSet(dictPtr uintptr, ckey, cval *byte, flags int) int {
	return -1
}

func (s *procSet) dictFree(dictPtr uintptr) {}

func dllDirFromExe(exePath string) string { return "" }

func newWritePacketCallback(fn func(opaque, buf uintptr, size int) uintptr) (uintptr, any) {
	return 0, nil
}

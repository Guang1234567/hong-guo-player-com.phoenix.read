package vffgo

import "sort"

// bytePatch 在文件内固定偏移处等长覆写字节，不改变文件长度、不删除盒。
// 原样代理链路：头部盒类型四字节回写 / 加密辅助盒原地废成 free，载荷清零均走补丁。
type bytePatch struct {
	offset uint64
	data   []byte
}

// makeFreePatches 把一个加密相关盒原地废成 free：类型四字节改 "free"，载荷清零。
// 盒子不删除、长度不变，故补丁只覆盖原盒类型与载荷区间。
func makeFreePatches(b mp4Box) []bytePatch {
	if b.size < 8 {
		return nil
	}
	if b.headerSize == 8 {
		data := make([]byte, b.size-4)
		copy(data[:4], "free")
		return []bytePatch{{offset: b.offset + 4, data: data}}
	}
	// uuid 盒：头内含 16 字节 UUID，先回写类型，再把载荷（含 UUID 区）清零。
	patches := []bytePatch{{offset: b.offset + 4, data: []byte("free")}}
	if b.size > b.headerSize {
		patches = append(patches, bytePatch{
			offset: b.offset + b.headerSize,
			data:   make([]byte, b.size-b.headerSize),
		})
	}
	return patches
}

// isCENCAuxBox 判断 saiz/saio 辅助盒是否承载 CENC 辅助信息：
// flags 最低位为 1 时需看 scheme 字段（应为 "cenc"）；否则为通用辅助盒。
func isCENCAuxBox(payload []byte) bool {
	if len(payload) < 4 {
		return false
	}
	flags := uint32(payload[1])<<16 | uint32(payload[2])<<8 | uint32(payload[3])
	if flags&1 == 0 {
		return true
	}
	if len(payload) < 12 {
		return false
	}
	return string(payload[4:8]) == "cenc"
}

// applyBytePatches 在 buf（代表 [fileOffset, fileOffset+len(buf))）上就地应用补丁。
// 补丁按偏移升序，二分定位首个与 buf 区间相交的补丁后顺序应用，越界部分截断。
func applyBytePatches(buf []byte, fileOffset uint64, patches []bytePatch) {
	if len(patches) == 0 || len(buf) == 0 {
		return
	}
	bufEnd := fileOffset + uint64(len(buf))
	i := sort.Search(len(patches), func(idx int) bool {
		return patches[idx].offset+uint64(len(patches[idx].data)) > fileOffset
	})
	for ; i < len(patches); i++ {
		pt := patches[i]
		if pt.offset >= bufEnd {
			break
		}
		ptEnd := pt.offset + uint64(len(pt.data))
		ovStart := max(fileOffset, pt.offset)
		ovEnd := min(bufEnd, ptEnd)
		copy(buf[ovStart-fileOffset:ovEnd-fileOffset], pt.data[ovStart-pt.offset:ovEnd-pt.offset])
	}
}

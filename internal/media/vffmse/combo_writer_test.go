//go:build windows

package vffmse

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// TestMakeComboSample 在保留负 ctts（dts_shift>0）的 negcts 样本上，把现有 elst
// 第二条目的 media_time 从 0 改为 1024（>0），触发 min_corrected_pts>0，造出两个
// 折减源同时非零的组合容器。仅同长度改写 32 位字段，不改变任何 box 尺寸。
func TestMakeComboSample(t *testing.T) {
	src := filepath.Join("..", "..", "..", "bin", "probe_negcts.mp4")
	data, err := os.ReadFile(src)
	if err != nil {
		t.Skipf("source missing: %v", err)
	}
	_, po, _, ok := findBox(data, 0, len(data), "elst")
	if !ok {
		t.Fatal("elst not found")
	}
	version := data[po]
	count := binary.BigEndian.Uint32(data[po+4 : po+8])
	if version != 0 || count < 2 {
		t.Fatalf("unexpected elst version=%d count=%d", version, count)
	}
	// entry1 media_time：entry0 占 12 字节，entry1 = duration(4)+media_time(4)+rate(4)。
	mtField := po + 8 + 12 + 4
	old := int32(binary.BigEndian.Uint32(data[mtField : mtField+4]))
	binary.BigEndian.PutUint32(data[mtField:mtField+4], uint32(int32(1024)))

	dst := filepath.Join("..", "..", "..", "bin", "probe_combo2.mp4")
	if err := os.WriteFile(dst, data, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s, entry1 media_time %d -> 1024", dst, old)
}

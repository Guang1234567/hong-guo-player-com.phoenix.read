//go:build windows

package vff

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Guang1234567/hong-guo-player-com.phoenix.read/internal/media/ffmpeg_binding"
)

// TestBuiltinLibLoads 校验项目内归集的 ffmpeg dll 目录可被完整加载（依赖闭包齐全）。
// 仅触发 LoadLibrary 与符号解析，不打开网络流 / 本地样本；缺依赖会在 Load 阶段报错。
func TestBuiltinLibLoads(t *testing.T) {
	// 包目录 internal/media/vff → 项目根两级再上一级。
	root := filepath.Join("..", "..", "..")
	candidates := []string{}
	if dir := os.Getenv("VFF_FFMPEG_DIR"); dir != "" {
		candidates = append(candidates, dir)
	}
	candidates = append(candidates, filepath.Join(root, "lib", "ffmpeg", "9.1.0", "windows-x64"))
	var dir string
	for _, c := range candidates {
		if abs, err := filepath.Abs(c); err == nil {
			c = abs
		}
		if _, err := os.Stat(filepath.Join(c, binding.AvformatDLL)); err == nil {
			dir = c
			break
		}
	}
	if dir == "" {
		t.Skip("built-in ffmpeg dll dir not found")
	}
	t.Logf("loading dll dir: %s", dir)

	b, err := binding.Load(dir)
	if err != nil {
		t.Fatalf("loadBinding failed: %v", err)
	}
	if !b.Available() {
		t.Fatal("binding not available")
	}
	t.Logf("avformat version=0x%06x", b.Version())
}

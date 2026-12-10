//go:build !windows

package media

import (
	"context"
	"os/exec"
)

// findFFmpegInExpandedPATH 仅 Windows 需要展开 PATH 中残留的 %VAR%；
// 其他平台 PATH 不使用该占位符，无需兜底，直接返回空。
func findFFmpegInExpandedPATH() string {
	return ""
}

// newFFmpegCommand 在非 Windows 平台无需隐藏控制台，直接返回普通命令。
func newFFmpegCommand(ctx context.Context, bin string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, bin, args...)
}

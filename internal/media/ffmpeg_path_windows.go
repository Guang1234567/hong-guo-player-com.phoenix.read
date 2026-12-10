//go:build windows

package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"golang.org/x/sys/windows"
)

// newFFmpegCommand 构造 ffmpeg 子进程命令，并在 Windows 下隐藏其控制台窗口，
// 避免 GUI（Wails）程序拉起 ffmpeg 时一闪而过的黑框。
// HideWindow 隐藏可能被创建的窗口；CREATE_NO_WINDOW 不分配新控制台，
// 效果等同 Electron spawn 的 windowsHide: true。
func newFFmpegCommand(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NO_WINDOW,
	}
	return cmd
}

// expandWindowsEnv 把字符串里的 %VAR% 替换为进程环境变量的值；
// 取不到的保持原样。用于系统未把嵌套 REG_EXPAND_SZ 展开进 PATH 的场景。
func expandWindowsEnv(s string) string {
	// winEnvVarRe 匹配 Windows 形式的环境变量占位符，如 %SCOOP_PATH%。
	winEnvVarRe := regexp.MustCompile(`%([^%]+)%`)
	return winEnvVarRe.ReplaceAllStringFunc(s, func(m string) string {
		name := strings.Trim(m, "%")
		if v, ok := os.LookupEnv(name); ok {
			return v
		}
		return m
	})
}

// findFFmpegInExpandedPATH 先展开 PATH 中残留的 %VAR%，再逐目录查找 ffmpeg.exe。
// 系统环境初始化偶尔不会二次展开嵌套变量（如 %SCOOP_PATH%），导致
// exec.LookPath 拿到的 PATH 里带字面量目录而找不到可执行文件。
func findFFmpegInExpandedPATH() string {
	expanded := expandWindowsEnv(os.Getenv("PATH"))
	for _, dir := range filepath.SplitList(expanded) {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, "ffmpeg.exe")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			return candidate
		}
	}
	return ""
}

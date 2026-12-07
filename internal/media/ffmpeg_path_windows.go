//go:build windows

package media

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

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

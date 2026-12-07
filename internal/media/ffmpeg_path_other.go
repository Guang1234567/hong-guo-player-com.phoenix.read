//go:build !windows

package media

// findFFmpegInExpandedPATH 仅 Windows 需要展开 PATH 中残留的 %VAR%；
// 其他平台 PATH 不使用该占位符，无需兜底，直接返回空。
func findFFmpegInExpandedPATH() string {
	return ""
}

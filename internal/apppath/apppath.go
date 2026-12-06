// Package apppath 提供应用数据目录的解析。
//
// 数据目录承载匿名设备档案、设置、本地解密/图片缓存与日志，
// 开发态与打包态位置统一在此解析。
package apppath

import (
	"os"
	"path/filepath"
)

// Dirs 是应用运行期用到的数据目录集合。
type Dirs struct {
	// Base 是应用数据根目录。
	Base string
	// Backend 是后端数据根目录（业务数据与日志均归其下）。
	Backend string
	// Data 是业务数据目录（设备身份、设置、媒体缓存）。
	Data string
	// Logs 是日志目录。
	Logs string
}

// Resolve 解析应用数据目录。
//
// 优先使用 HGPP_DATA_DIR 环境变量（便于测试与自定义），
// 否则使用系统用户数据目录下的应用子目录（开发态与打包态一致）。
// 目录布局：<Base>/backend/{data,logs} 归后端，<Base>/frontend 归 WebView2。
func Resolve() (Dirs, error) {
	base := os.Getenv("HGPP_DATA_DIR")
	if base == "" {
		base = defaultBase()
	}
	abs, err := filepath.Abs(base)
	if err != nil {
		return Dirs{}, err
	}
	backend := filepath.Join(abs, "backend")
	return Dirs{
		Base:    abs,
		Backend: backend,
		Data:    filepath.Join(backend, "data"),
		Logs:    filepath.Join(backend, "logs"),
	}, nil
}

// Ensure 创建所有数据目录。
func (d Dirs) Ensure() error {
	for _, dir := range []string{d.Base, d.Backend, d.Data, d.Logs} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// defaultBase 返回系统用户数据目录下的应用子目录。
func defaultBase() string {
	if os.Getenv("OS") == "Windows_NT" {
		if home, err := os.UserConfigDir(); err == nil {
			return filepath.Join(home, "hong-guo-player-com.phoenix.read")
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".hong-guo-player-com.phoenix.read")
	}
	return "hong-guo-player-data"
}

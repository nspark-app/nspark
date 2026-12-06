//go:build !windows

package project

import "io/fs"

// isLinkOrReparse 在非 Windows 平台按链接与特殊文件类型判断。
//
// 平台隔离在此完成；Windows 的重解析点判断见 paths_windows.go。
func isLinkOrReparse(info fs.FileInfo) bool {
	if info == nil {
		return false
	}

	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

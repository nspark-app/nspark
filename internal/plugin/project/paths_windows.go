//go:build windows

package project

import (
	"io/fs"
	"syscall"
)

// isLinkOrReparse 判断文件信息是否为符号链接、junction 或其他重解析点。
//
// Go 1.27 在 Windows 上把 junction 报告为 ModeIrregular，不能只检查
// ModeSymlink。这里优先读取 Lstat/Stat 返回的 Win32 文件属性，不沿既有
// 字符串路径再次打开目标，避免破坏 os.Root 的路径约束；属性不可用时退回
// 类型位判断。
func isLinkOrReparse(info fs.FileInfo) bool {
	if info == nil {
		return false
	}
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		if data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return true
		}
	}

	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

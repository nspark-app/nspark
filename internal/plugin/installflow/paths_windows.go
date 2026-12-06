//go:build windows

package installflow

import (
	"io/fs"
	"syscall"
)

// localPluginStorePlatformError 报告 Windows 平台的安装 Store 支持状态。
func localPluginStorePlatformError() error { return nil }

// pluginPathUnsafe 报告文件信息是否指向链接、junction 或其他重解析点。
//
// Windows 优先读取 FileInfo.Sys 的 Win32 文件属性；即使某些名称代理没有
// 被 ModeSymlink 标记，FILE_ATTRIBUTE_REPARSE_POINT 也能识别。Sys 不可用
// 时退回 ModeSymlink 与 ModeIrregular，避免把无法判断的路径当作普通目录。
func pluginPathUnsafe(info fs.FileInfo) bool {
	if info == nil {
		return true
	}
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok &&
		data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return true
	}

	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

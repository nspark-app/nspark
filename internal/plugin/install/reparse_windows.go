//go:build windows

package install

import (
	"io/fs"
	"syscall"
)

// iconPathUnsafe 从已取得的文件信息判断链接、junction 或其他重解析点。
// 不按字符串路径再次打开目标，保留 os.Root 的路径读取边界；Go 在 Windows
// 上可能把 junction 标记为 ModeIrregular，不能只检查 ModeSymlink。
func iconPathUnsafe(info fs.FileInfo) bool {
	if info == nil {
		return true
	}
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok &&
		data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return true
	}

	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

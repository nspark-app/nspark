//go:build windows

package storage

import (
	"io/fs"
	"syscall"
)

func unsafeFileInfo(info fs.FileInfo) bool {
	if info == nil {
		return true
	}
	if data, ok := info.Sys().(*syscall.Win32FileAttributeData); ok &&
		data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return true
	}
	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

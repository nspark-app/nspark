package syncprofile

import (
	"io/fs"
	"syscall"
)

const supportedPlatform = true

func unsafeInfo(info fs.FileInfo) bool {
	if info == nil {
		return true
	}
	if attributes, ok := info.Sys().(*syscall.Win32FileAttributeData); ok &&
		attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return true
	}
	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

package settings

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

const preferencePlatformSupported = true

func lockPreferences(file *os.File) error {
	return windows.LockFileEx(
		windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, new(windows.Overlapped),
	)
}

func preferenceUnsafeInfo(info fs.FileInfo) bool {
	if info == nil {
		return true
	}
	if attributes, ok := info.Sys().(*syscall.Win32FileAttributeData); ok &&
		attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return true
	}
	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

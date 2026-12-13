//go:build windows

package syncdata

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/windows"
)

const storePlatformSupported = true

func lockSyncData(file *os.File) error {
	err := windows.LockFileEx(
		windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, new(windows.Overlapped),
	)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrStoreLocked
	}
	if err != nil {
		return ErrStore
	}
	return nil
}

func unsafeStoreInfo(info fs.FileInfo) bool {
	if info == nil {
		return true
	}
	if attributes, ok := info.Sys().(*syscall.Win32FileAttributeData); ok &&
		attributes.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return true
	}
	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

//go:build !windows

package storage

import "io/fs"

func unsafeFileInfo(info fs.FileInfo) bool {
	return info == nil || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

//go:build !windows

package syncprofile

import "io/fs"

const supportedPlatform = false

func unsafeInfo(info fs.FileInfo) bool {
	return info == nil || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

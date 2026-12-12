//go:build !windows

package syncjournal

import (
	"io/fs"
	"os"
)

const supportedPlatform = false

func acquireLock(*os.File) error { return ErrUnsupportedPlatform }

func unsafeInfo(info fs.FileInfo) bool {
	return info == nil || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

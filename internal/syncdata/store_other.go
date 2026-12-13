//go:build !windows

package syncdata

import (
	"io/fs"
	"os"
)

const storePlatformSupported = false

func lockSyncData(*os.File) error { return ErrStore }

func unsafeStoreInfo(info fs.FileInfo) bool {
	return info == nil || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

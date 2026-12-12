//go:build !windows

package settings

import (
	"io/fs"
	"os"
)

const preferencePlatformSupported = false

func lockPreferences(*os.File) error { return ErrPreferenceStore }

func preferenceUnsafeInfo(info fs.FileInfo) bool {
	return info == nil || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

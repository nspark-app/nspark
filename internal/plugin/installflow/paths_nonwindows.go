//go:build !windows

package installflow

import (
	"io/fs"

	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// localPluginStorePlatformError 明确沿用 Store 的非 Windows 不支持哨兵。
//
// 本模块只完成 Windows 首发接线，不在其他平台创建安装根或猜测替代原语。
func localPluginStorePlatformError() error { return install.ErrUnsupportedPlatform }

// pluginPathUnsafe 在非 Windows 平台退回文件模式判断。
//
// Windows 专属的 reparse 属性不可用；ModeSymlink 与 ModeIrregular 仍能
// 拒绝符号链接和特殊文件，调用方据此保持一致的失败语义。
func pluginPathUnsafe(info fs.FileInfo) bool {
	if info == nil {
		return true
	}

	return info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

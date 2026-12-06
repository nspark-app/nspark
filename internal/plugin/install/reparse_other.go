//go:build !windows

package install

import "io/fs"

// iconPathUnsafe 拒绝链接或无法作为普通资源解释的文件信息。
// 非 Windows 不推导 Windows 重解析点语义，也不改变 Store 的平台支持范围。
func iconPathUnsafe(info fs.FileInfo) bool {
	return info == nil || info.Mode()&(fs.ModeSymlink|fs.ModeIrregular) != 0
}

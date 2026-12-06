//go:build !windows

package install

import "os"

// storeLockSupported 表示本平台尚未实现 Store 所需的文件锁与替换原语。
//
// Windows 是首发平台；这里只为非 Windows 保留可编译的明确“不支持”分支，
// 不以跨平台工作阻塞本轮。
func storeLockSupported() bool { return false }

// lockStoreFile 在非 Windows 平台明确返回不支持。
func lockStoreFile(*os.File) error { return ErrUnsupportedPlatform }

// unlockStoreFile 在非 Windows 平台明确返回不支持。
func unlockStoreFile(*os.File) error { return ErrUnsupportedPlatform }

// replaceCurrentFile 在非 Windows 平台明确返回不支持。
func replaceCurrentFile(*os.Root, string, string) error { return ErrUnsupportedPlatform }

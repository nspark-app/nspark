//go:build windows

package install

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// storeLockSupported 表示本平台实现了 Store 所需的文件锁与替换原语。
func storeLockSupported() bool { return true }

// lockStoreFile 用 LockFileEx 取得进程持有的独占文件锁。
//
// 锁覆盖锁文件的第一个字节；进程终止或句柄关闭后由 OS 释放。它是写入者
// 互斥，不是对安装根其他文件的操作系统沙箱。
func lockStoreFile(file *os.File) error {
	return windows.LockFileEx(
		windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, new(windows.Overlapped),
	)
}

// unlockStoreFile 释放 lockStoreFile 取得的文件锁。
func unlockStoreFile(file *os.File) error {
	return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, new(windows.Overlapped))
}

// replaceCurrentFile 用 MoveFileEx 原子式替换 current 指针。
//
// 目标已存在时由 MOVEFILE_REPLACE_EXISTING 直接替换，不先删除旧指针；
// MOVEFILE_WRITE_THROUGH 让调用在移动落盘后才返回。该原语只保证这一次
// 目录项替换，不把版本文件、数据库或用户数据纳入跨资源原子事务，也不
// 承诺断电一致性。
func replaceCurrentFile(root *os.Root, tempLogical, currentLogical string) error {
	tempLocal, err := localizeLogical(tempLogical)
	if err != nil {
		return err
	}
	currentLocal, err := localizeLogical(currentLogical)
	if err != nil {
		return err
	}

	from, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), tempLocal))
	if err != nil {
		return fmt.Errorf("install: encode temp path: %w", err)
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(root.Name(), currentLocal))
	if err != nil {
		return fmt.Errorf("install: encode current path: %w", err)
	}

	if err := windows.MoveFileEx(
		from,
		to,
		windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH,
	); err != nil {
		return fmt.Errorf("install: replace current: %w", err)
	}

	return nil
}

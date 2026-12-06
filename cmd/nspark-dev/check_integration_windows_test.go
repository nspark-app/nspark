//go:build windows && integration

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/plugin/install"
)

// checkCleanupContext 在检查器建立独占暂存后同步持有不共享删除的真实目录句柄。
// 这里只占用 t.TempDir 中的新目录，并取消真实 context，不依赖后台轮询。
type checkCleanupContext struct {
	context.Context
	t         *testing.T
	parent    string
	cancel    context.CancelFunc
	handle    windows.Handle
	directory string
}

func (c *checkCleanupContext) Err() error {
	if err := c.Context.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(c.parent)
	if err != nil {
		c.t.Fatalf("读取隔离暂存目录失败: %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "nspark-install-") {
			continue
		}
		c.directory = filepath.Join(c.parent, entry.Name())
		name, err := windows.UTF16PtrFromString(c.directory)
		if err != nil {
			c.t.Fatal(err)
		}
		c.handle, err = windows.CreateFile(
			name,
			windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS,
			0,
		)
		if err != nil {
			c.t.Fatalf("占用隔离目录失败: %v", err)
		}
		c.cancel()
		break
	}

	return c.Context.Err()
}

// TestPrepareInstallCleanupFailureRetainsOwner 覆盖具体指针转接口时不能丢掉失败 owner。
func TestPrepareInstallCleanupFailureRetainsOwner(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	fixture := &checkCleanupContext{
		Context: ctx, t: t, parent: parent, cancel: cancel, handle: windows.InvalidHandle,
	}
	unlock := func() {
		if fixture.handle != windows.InvalidHandle {
			handle := fixture.handle
			fixture.handle = windows.InvalidHandle
			if err := windows.CloseHandle(handle); err != nil {
				t.Errorf("释放隔离目录占用失败: %v", err)
			}
		}
	}
	t.Cleanup(unlock)

	prepared, err := prepareInstall(fixture, validTestPackage(t), parent, newDevPolicy(1, "0.5.0", nil))
	if !errors.Is(err, context.Canceled) || !errors.Is(err, install.ErrCleanup) || fixture.directory == "" {
		t.Fatalf("未命中真实取消与删除失败: owner=%v error=%v", prepared != nil, err)
	}
	if prepared == nil {
		t.Fatal("prepareInstall 把失败的非 nil Prepared 丢弃了")
	}
	t.Cleanup(func() {
		unlock()
		if err := prepared.Close(); err != nil {
			t.Errorf("释放失败准备: %v", err)
		}
	})
	unlock()
	if err := prepared.Close(); err != nil {
		t.Fatalf("解除占用后 Close 失败: %v", err)
	}
	assertDirEmpty(t, parent)
}

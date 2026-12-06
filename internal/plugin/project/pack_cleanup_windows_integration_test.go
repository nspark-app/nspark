//go:build windows && integration

package project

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

// packCleanupContext 在正式包复核创建独占目录后，同步占用目录并取消真实 context。
// 不占用项目源目录或打包目录，不执行 bundle，也不依赖后台轮询。
type packCleanupContext struct {
	context.Context
	t         *testing.T
	parent    string
	cancel    context.CancelFunc
	directory string
	handle    windows.Handle
}

func (c *packCleanupContext) Err() error {
	if err := c.Context.Err(); err != nil {
		return err
	}
	entries, err := os.ReadDir(c.parent)
	if err != nil {
		c.t.Fatalf("读取隔离输出父目录失败: %v", err)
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
			c.t.Fatalf("占用隔离校验目录失败: %v", err)
		}
		c.cancel()
		break
	}

	return c.Context.Err()
}

// TestPackPrepareFailureClosesOwner 验证 failed verification owner 被重试关闭，错误如实保留。
// Pack 不新增恢复 API：仍无法清理时保留精确现场，绝不发布最终包。
func TestPackPrepareFailureClosesOwner(t *testing.T) {
	directory, _ := createTestProject(t)
	parent := t.TempDir()
	output := filepath.Join(parent, "failed.nspark")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	fixture := &packCleanupContext{
		Context: ctx, t: t, parent: parent, cancel: cancel, handle: windows.InvalidHandle,
	}
	t.Cleanup(func() {
		if fixture.handle != windows.InvalidHandle {
			if err := windows.CloseHandle(fixture.handle); err != nil {
				t.Errorf("释放隔离校验目录占用失败: %v", err)
			}
		}
	})

	_, err := packWithCompiler(fixture, directory, output, PackOptions{Policy: testPolicy()}, stubBundle(t, "not executed"))
	if !errors.Is(err, ErrVerify) || !errors.Is(err, context.Canceled) || !errors.Is(err, install.ErrCleanup) {
		t.Fatalf("未命中真实校验取消与删除失败: %v", err)
	}
	if !strings.Contains(err.Error(), "close failed verification staging") {
		t.Fatalf("Pack 未尝试 Close 失败返回的 owner: %v", err)
	}
	mustNotExist(t, output)
	entries, readErr := os.ReadDir(parent)
	if readErr != nil || fixture.directory == "" || len(entries) != 1 || entries[0].Name() != filepath.Base(fixture.directory) {
		t.Fatalf("未精确保留清理失败目录或误保留打包暂存: entries=%v error=%v", entries, readErr)
	}
}

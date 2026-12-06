//go:build windows && integration

package install

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

// TestWindowsCurrentOccupiedReplaceFails 验证真实 Windows 文件占用下
// MoveFileEx 替换 current 失败时，提交点未到达并回滚本事务。
//
// 该测试需要显式 `-tags integration`，不属于默认 headless 测试；它不执行
// 插件、不接触真实用户目录，只使用 t.TempDir 内的小型测试包。
func TestWindowsCurrentOccupiedReplaceFails(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	sourceDir := t.TempDir()

	store := openStore(t, root)
	defer func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	first := mustCommit(t, store, mustPrepare(t, store,
		storePackage(t, sourceDir, "demo.nspark", "1.0.0")), "")
	prepared := mustPrepare(t, store, storePackage(t, sourceDir, "demo.nspark", "2.0.0"))

	// 以不共享删除的方式持有 current，允许读取但拒绝 MoveFileEx 替换。
	currentPath := filepath.Join(root, storeTestID, currentFilename)
	name, err := windows.UTF16PtrFromString(currentPath)
	if err != nil {
		t.Fatalf("UTF16PtrFromString() error = %v", err)
	}
	handle, err := windows.CreateFile(
		name,
		windows.GENERIC_READ,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		t.Fatalf("CreateFile(current) error = %v", err)
	}
	defer func() { _ = windows.CloseHandle(handle) }()

	_, commitErr := store.Commit(ctx, prepared, first.Record.TransactionID)
	var stateErr *CommitError
	if !errors.As(commitErr, &stateErr) || stateErr.State != CommitNotCommitted || stateErr.Committed {
		t.Fatalf("Commit() error = %v, want not_committed", commitErr)
	}

	// current 保持旧引用，新版本已回滚。
	if got := readCurrentRecord(t, root, storeTestID); got.TransactionID != first.Record.TransactionID {
		t.Fatalf("current transaction = %q, want %q", got.TransactionID, first.Record.TransactionID)
	}
	if entries, err := os.ReadDir(filepath.Join(root, storeTestID, versionsDirname)); err != nil || len(entries) != 1 {
		t.Fatalf("versions after occupied replace = %v, %v", entries, err)
	}
	assertDirEmpty(t, filepath.Join(root, storeTestID, transactionsDirname))
}

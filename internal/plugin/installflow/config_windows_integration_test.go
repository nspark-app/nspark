//go:build windows && integration

package installflow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

// TestOpenLocalStoreDirectoryCreationPermissionDenied 用真实 DACL 拒绝创建子目录。
// 目录仍可读取，确保失败来自安装根初始化，而不是源插件包或 Store 恢复。
func TestOpenLocalStoreDirectoryCreationPermissionDenied(t *testing.T) {
	dataDir, restore := denyTestDirectoryCreation(t)

	store, err := OpenLocalStore(t.Context(), dataDir)
	if store != nil {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("unexpected Store.Close() error = %v", closeErr)
		}
		t.Fatal("OpenLocalStore() returned a Store despite the denied directory creation")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("OpenLocalStore() error = %v, want fs.ErrPermission", err)
	}
	phase, message, isError, blocked := failureState(err)
	t.Logf("真实目录创建失败: permission=%v directory=%v phase=%q message=%q",
		errors.Is(err, fs.ErrPermission), errors.Is(err, errInvalidPluginDataDir), phase, message)
	if !errors.Is(err, errInvalidPluginDataDir) {
		t.Errorf("OpenLocalStore() error = %v, want installation directory context", err)
	}
	if phase != Unavailable || message != MessageInstallDirectory || !isError || blocked {
		t.Errorf("failureState() = %q/%q/error %v/blocked %v, want unavailable/directory/true/false",
			phase, message, isError, blocked)
	}
	if _, err := os.Lstat(filepath.Join(dataDir, storeDirname)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("plugins Lstat() error = %v, want fs.ErrNotExist", err)
	}

	// 显式恢复并验证后再重新打开；断言失败时 Cleanup 仍负责恢复 DACL。
	if err := restore(); err != nil {
		t.Fatalf("restore test directory DACL: %v", err)
	}
	reopened := openTestPluginStore(t, dataDir)
	if err := reopened.Close(); err != nil {
		t.Fatalf("Store.Close() after restoring access: %v", err)
	}
}

// TestPluginWorkerDirectoryCreationPermissionDenied 验证后台发布不可用并拒绝导入。
// 恢复权限后显式刷新可以重试，随后源包缺失仍属于可重试的文件访问错误。
func TestPluginWorkerDirectoryCreationPermissionDenied(t *testing.T) {
	dataDir, restore := denyTestDirectoryCreation(t)
	installer, _ := newTestInstaller(t, context.Background(), dataDir, testOptions())
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	failed := waitForState(t, installer, "目录权限失败", func(state State) bool {
		return state.Error && !state.Busy()
	})
	if failed.Phase != Unavailable || failed.Message != MessageInstallDirectory || failed.RecoveryRequired {
		t.Errorf("failed state = %+v, want unavailable/directory without recovery requirement", failed)
	}
	if failed.Phase == Unavailable {
		missingPackage := filepath.Join(t.TempDir(), "missing.nspark")
		if err := installer.Prepare(missingPackage); !errors.Is(err, ErrUnavailable) {
			t.Errorf("Prepare() error = %v, want ErrUnavailable", err)
		}
	}

	if err := restore(); err != nil {
		t.Fatalf("restore test directory DACL: %v", err)
	}
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() after restoring access: %v", err)
	}
	waitForState(t, installer, "恢复权限后的刷新", func(state State) bool {
		return state.Revision > failed.Revision && state.Phase == Idle && !state.Error
	})
	missingPackage := filepath.Join(t.TempDir(), "missing.nspark")
	if err := installer.Prepare(missingPackage); err != nil {
		t.Fatalf("Prepare(missing package) error = %v", err)
	}
	sourceFailed := waitForState(t, installer, "源包不存在", func(state State) bool {
		return state.Error && !state.Busy()
	})
	if sourceFailed.Phase != Idle || sourceFailed.Message != MessageFileAccess || sourceFailed.RecoveryRequired {
		t.Fatalf("source failure state = %+v, want retryable file access failure", sourceFailed)
	}
}

// denyTestDirectoryCreation 只在自身新建的空测试子目录上拒绝当前用户创建目录。
// 预先持有可恢复 DACL 的句柄且不共享删除，避免恢复时重新解析可替换的路径；
// 拒绝项不继承，不改真实目录、不启用特权，恢复必须在句柄关闭和 TempDir 清理前完成。
func denyTestDirectoryCreation(t *testing.T) (string, func() error) {
	t.Helper()

	parent := t.TempDir()
	dataDir := filepath.Join(parent, "data")
	if !filepath.IsAbs(dataDir) || filepath.Dir(dataDir) != parent {
		t.Fatal("ACL test target must be an absolute direct child of TempDir")
	}
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatalf("create ACL test directory: %v", err)
	}
	if _, err := validateLocalPluginDataDir(dataDir); err != nil {
		t.Fatalf("validate ACL test directory: %v", err)
	}
	path, err := windows.UTF16PtrFromString(dataDir)
	if err != nil {
		t.Fatalf("encode ACL test directory path: %v", err)
	}
	handle, err := windows.CreateFile(path,
		windows.READ_CONTROL|windows.WRITE_DAC|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Skipf("当前环境无法取得测试目录 DACL 恢复句柄: %v", err)
		}
		t.Fatalf("open ACL test directory handle: %v", err)
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(handle); err != nil {
			t.Errorf("close ACL test directory handle: %v", err)
		}
	})
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		t.Fatalf("inspect ACL test directory handle: %v", err)
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 ||
		info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		t.Fatal("ACL test handle must reference an ordinary directory")
	}

	original, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatalf("read test directory DACL: %v", err)
	}
	originalACL, _, err := original.DACL()
	if err != nil {
		t.Fatalf("extract test directory DACL: %v", err)
	}
	if originalACL == nil {
		t.Skip("测试目录没有可安全合并的 DACL")
	}
	originalSDDL := original.String()
	if originalSDDL == "" {
		t.Fatal("cannot serialize the original test directory DACL")
	}
	control, _, err := original.Control()
	if err != nil {
		t.Fatalf("read test directory DACL control: %v", err)
	}
	restoreFlags := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.UNPROTECTED_DACL_SECURITY_INFORMATION)
	if control&windows.SE_DACL_PROTECTED != 0 {
		restoreFlags = windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION
	}

	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatalf("query test process user SID: %v", err)
	}
	// TrusteeValue 保存 uintptr，必须在原生 ACL 构造调用期间固定 SID 内存。
	var pinner runtime.Pinner
	pinner.Pin(user.User.Sid)
	defer pinner.Unpin()
	deniedACL, err := windows.ACLFromEntries([]windows.EXPLICIT_ACCESS{{
		AccessPermissions: windows.FILE_APPEND_DATA, // 对目录表示 FILE_ADD_SUBDIRECTORY。
		AccessMode:        windows.DENY_ACCESS,
		Inheritance:       windows.NO_INHERITANCE,
		Trustee: windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_USER,
			TrusteeValue: windows.TrusteeValueFromSID(user.User.Sid),
		},
	}}, originalACL)
	if err != nil {
		t.Fatalf("construct denied test directory DACL: %v", err)
	}

	restored := false
	restore := func() error {
		if restored {
			return nil
		}
		if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, restoreFlags,
			nil, nil, originalACL, nil); err != nil {
			return fmt.Errorf("restore original dacl: %w", err)
		}
		current, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if err != nil {
			return fmt.Errorf("verify restored dacl: %w", err)
		}
		if current.String() != originalSDDL {
			return errors.New("restored test directory dacl differs from the original")
		}
		restored = true

		return nil
	}
	// 在修改前登记恢复；设置权限失败或测试断言失败也不能跳过恢复。
	t.Cleanup(func() {
		if err := restore(); err != nil {
			t.Errorf("restore test directory DACL: %v", err)
		}
	})
	if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil, nil, deniedACL, nil); err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
			t.Skipf("当前环境无法设置测试目录 DACL: %v", err)
		}
		t.Fatalf("set denied test directory DACL: %v", err)
	}

	return dataDir, restore
}

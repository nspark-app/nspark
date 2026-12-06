//go:build windows && integration

package install

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// stagingCleanupFailureContext 复用阶段边界的 context 检查，同步占用刚创建的目录。
// 真实 Windows 句柄不共享 DELETE，使删除必然失败；不靠轮询、sleep 或全局钩子。
// 除测试自己的独占暂存外，不读取或占用任何用户文件。
type stagingCleanupFailureContext struct {
	context.Context
	t                  *testing.T
	parent             string
	cancel             context.CancelFunc
	cancelAfterStaging bool
	directory          string
	handle             windows.Handle
}

func newStagingCleanupFailureContext(t *testing.T, parent string, cancelAfterStaging bool) *stagingCleanupFailureContext {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	fixture := &stagingCleanupFailureContext{
		Context: ctx, t: t, parent: parent, cancel: cancel,
		cancelAfterStaging: cancelAfterStaging, handle: windows.InvalidHandle,
	}
	t.Cleanup(fixture.unlock)

	return fixture
}

// Err 在生产流程第一次检查已创建的暂存时持有目录，再选择是否取消真实 context。
func (c *stagingCleanupFailureContext) Err() error {
	if err := c.Context.Err(); err != nil {
		return err
	}
	if c.directory != "" {
		return nil
	}

	entries, err := os.ReadDir(c.parent)
	if err != nil {
		c.t.Fatalf("读取隔离暂存父目录失败: %v", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), stagingPattern) {
			continue
		}
		directory := filepath.Join(c.parent, entry.Name())
		name, err := windows.UTF16PtrFromString(directory)
		if err != nil {
			c.t.Fatalf("转换隔离目录路径失败: %v", err)
		}
		handle, err := windows.CreateFile(
			name,
			windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
			nil,
			windows.OPEN_EXISTING,
			windows.FILE_FLAG_BACKUP_SEMANTICS,
			0,
		)
		if err != nil {
			c.t.Fatalf("占用隔离暂存目录失败: %v", err)
		}
		c.directory, c.handle = directory, handle
		if c.cancelAfterStaging {
			c.cancel()
		}

		break
	}

	return c.Context.Err()
}

func (c *stagingCleanupFailureContext) unlock() {
	if c.handle == windows.InvalidHandle {
		return
	}
	handle := c.handle
	c.handle = windows.InvalidHandle
	if err := windows.CloseHandle(handle); err != nil {
		c.t.Errorf("释放隔离目录占用句柄失败: %v", err)
	}
}

type prepareCleanupFailureCase struct {
	name               string
	cancelAfterStaging bool
	modify             func([]zipEntry, *Policy) []zipEntry
	want               error
}

func prepareCleanupFailureCases() []prepareCleanupFailureCase {
	return []prepareCleanupFailureCase{
		{name: "暂存后取消", cancelAfterStaging: true, want: context.Canceled},
		{
			name: "清单解析失败", want: manifest.ErrInvalidManifest,
			modify: func(entries []zipEntry, _ *Policy) []zipEntry {
				entries[0].data = []byte("{broken")
				return entries
			},
		},
		{
			name: "入口校验失败", want: ErrMissingEntry,
			modify: func(entries []zipEntry, _ *Policy) []zipEntry {
				return append(entries[:1], entries[2:]...)
			},
		},
		{
			name: "兼容性失败", want: manifest.ErrIncompatibleHostAPI,
			modify: func(entries []zipEntry, policy *Policy) []zipEntry {
				policy.Host.APIVersion = 2
				return entries
			},
		},
	}
}

func cleanupFailurePackage(t *testing.T, tc prepareCleanupFailureCase) (string, Policy) {
	t.Helper()

	entries, policy := validEntries(), testPolicy()
	if tc.modify != nil {
		entries = tc.modify(entries, &policy)
	}

	return writePackage(t, t.TempDir(), "failed.nspark", entries...), policy
}

// assertCleanupOnlyPrepared 验证失败资源不可提交，删除失败仍持有精确目录并能重试。
func assertCleanupOnlyPrepared(t *testing.T, fixture *stagingCleanupFailureContext, prepared *Prepared, store *Store) {
	t.Helper()
	if prepared == nil {
		t.Fatal("删除暂存失败却返回 nil Prepared，精确清理 owner 丢失")
	}
	t.Cleanup(func() {
		fixture.unlock()
		if err := prepared.Close(); err != nil {
			t.Errorf("释放失败准备的隔离目录: %v", err)
		}
	})
	if prepared.Directory() != fixture.directory || prepared.state == preparedNew {
		t.Fatalf("失败准备不是精确 cleanup-only owner: directory=%q state=%d", prepared.Directory(), prepared.state)
	}
	if prepared.Manifest().ID != "" {
		t.Fatal("未通过准备的 owner 不应提供可用清单预览")
	}
	if store != nil {
		if prepared.owner != store || prepared.staging == "" {
			t.Fatal("Store.Prepare 未保留失败 Prepared 的归属")
		}
		if result, err := store.Commit(context.Background(), prepared, ""); !errors.Is(err, ErrPreparedClosed) || result.Committed {
			t.Fatalf("cleanup-only Prepared 被提交或未明确拒绝: result=%+v error=%v", result, err)
		}
		if len(store.Snapshot()) != 0 {
			t.Fatal("失败准备产生安装记录")
		}
	}
	if err := prepared.Close(); !errors.Is(err, ErrCleanup) || prepared.Directory() != fixture.directory {
		t.Fatalf("占用未解除时 Close 丢失 owner: directory=%q error=%v", prepared.Directory(), err)
	}
	fixture.unlock()
	if err := prepared.Close(); err != nil {
		t.Fatalf("解除占用后重试 Close 失败: %v", err)
	}
	if err := prepared.Close(); err != nil || prepared.Directory() != "" {
		t.Fatalf("成功清理后 Close 非幂等: directory=%q error=%v", prepared.Directory(), err)
	}
	if _, err := os.Stat(fixture.directory); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("成功清理后独占暂存仍存在: %v", err)
	}
}

func TestPrepareCleanupFailureReturnsOwner(t *testing.T) {
	for _, tc := range prepareCleanupFailureCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			parent := t.TempDir()
			filename, policy := cleanupFailurePackage(t, tc)
			fixture := newStagingCleanupFailureContext(t, parent, tc.cancelAfterStaging)
			prepared, err := Prepare(fixture, filename, parent, policy)
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrCleanup) || fixture.directory == "" {
				t.Fatalf("未命中真实失败与删除失败: owner=%v directory=%q error=%v", prepared != nil, fixture.directory, err)
			}
			assertCleanupOnlyPrepared(t, fixture, prepared, nil)
			if _, err := os.Stat(filename); err != nil {
				t.Fatalf("失败清理影响源包: %v", err)
			}
		})
	}
}

func TestStorePrepareCleanupFailureReturnsOwner(t *testing.T) {
	for _, tc := range prepareCleanupFailureCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			store := openStore(t, root)
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Errorf("关闭隔离 Store: %v", err)
				}
			})
			filename, policy := cleanupFailurePackage(t, tc)
			fixture := newStagingCleanupFailureContext(t, filepath.Join(root, stagingDirname), tc.cancelAfterStaging)
			prepared, err := store.Prepare(fixture, filename, policy)
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrCleanup) || fixture.directory == "" {
				t.Fatalf("未命中真实失败与删除失败: owner=%v directory=%q error=%v", prepared != nil, fixture.directory, err)
			}
			assertCleanupOnlyPrepared(t, fixture, prepared, store)
		})
	}
}

func TestPrepareSessionCleanupFailureBeforePreviewReturnsOwner(t *testing.T) {
	for _, tc := range prepareCleanupFailureCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			store := openStore(t, root)
			t.Cleanup(func() {
				if err := store.Close(); err != nil {
					t.Errorf("关闭隔离 Store: %v", err)
				}
			})
			filename, policy := cleanupFailurePackage(t, tc)
			fixture := newStagingCleanupFailureContext(t, filepath.Join(root, stagingDirname), tc.cancelAfterStaging)
			session, err := PrepareSession(fixture, store, filename, policy)
			if !errors.Is(err, tc.want) || !errors.Is(err, ErrCleanup) || fixture.directory == "" {
				t.Fatalf("未命中真实失败与删除失败: owner=%v directory=%q error=%v", session != nil, fixture.directory, err)
			}
			if session == nil {
				t.Fatal("准备阶段清理失败却返回 nil Session，精确清理 owner 丢失")
			}
			t.Cleanup(func() {
				fixture.unlock()
				if err := session.Close(); err != nil {
					t.Errorf("释放 cleanup-only Session: %v", err)
				}
			})
			if preview := session.Preview(); preview.Manifest.ID != "" || preview.Current != nil || preview.IconDataURI != "" {
				t.Fatalf("失败会话不应提供成功预览: %+v", preview)
			}
			if result, err := session.Confirm(context.Background()); !errors.Is(err, ErrSessionClosed) || result.Committed {
				t.Fatalf("失败会话未拒绝确认: result=%+v error=%v", result, err)
			}
			owner := session.prepared
			if owner == nil || owner.Directory() != fixture.directory || owner.state == preparedNew {
				t.Fatal("失败 Session 未持有精确的 cleanup-only Prepared")
			}
			if result, err := store.Commit(context.Background(), owner, ""); !errors.Is(err, ErrPreparedClosed) || result.Committed {
				t.Fatalf("失败会话的 Prepared 未拒绝提交: result=%+v error=%v", result, err)
			}
			if err := session.Close(); !errors.Is(err, ErrCleanup) || session.prepared != owner || owner.Directory() != fixture.directory {
				t.Fatalf("失败 Close 未保留精确 owner: %v", err)
			}
			fixture.unlock()
			if err := session.Close(); err != nil || session.prepared != nil {
				t.Fatalf("解除占用后 Session 未完成清理: %v", err)
			}
			if err := session.Close(); err != nil {
				t.Fatalf("cleanup-only Session 清理后非幂等: %v", err)
			}
			if _, err := os.Stat(fixture.directory); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("Session 清理后暂存仍存在: %v", err)
			}
			if len(store.Snapshot()) != 0 {
				t.Fatal("失败会话产生安装记录")
			}
		})
	}
}

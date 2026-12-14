package install

import (
	"context"
	"errors"
	"io/fs"
	"reflect"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

// MissingResourceError 只在事务恢复完成、记录和实际清单一致但包内资源缺失时返回。
// 保留原安装根供用户明确确认后复核，展示层只能取得独立的记录副本。
type MissingResourceError struct {
	root   string
	record catalog.Record
	cause  error
}

func (issue *MissingResourceError) Error() string {
	return "install: installed plugin resource missing: " + issue.cause.Error()
}

func (issue *MissingResourceError) Unwrap() []error {
	return []error{ErrRecovery, issue.cause}
}

func (issue *MissingResourceError) Record() catalog.Record {
	return issue.record.Clone()
}

// 图标不是普通文件时也会返回 ErrMissingIcon，只允许逐段复核为缺失的资源。
func (store *Store) missingInstalledResource(ctx context.Context, record catalog.Record, cause error) bool {
	var resource string
	switch {
	case errors.Is(cause, ErrMissingEntry):
		resource = record.Manifest.Entry
	case errors.Is(cause, ErrMissingIcon):
		resource = record.Manifest.Icon
	default:
		return false
	}
	if err := store.verifyUninstallPaths(ctx, record); err != nil {
		return false
	}
	local, err := localizeLogical(record.Directory + "/" + resource)
	if err != nil {
		return false
	}
	_, err = statIconSegments(store.root, local)
	return errors.Is(err, fs.ErrNotExist)
}

// Uninstall 重新锁定安装根并执行完整恢复。只有同一记录仍因同一资源缺失而
// 无法加载时，才在私有 Store 内复用卸载事务。调用方须重新打开安装根处理清理步骤。
func (issue *MissingResourceError) Uninstall(ctx context.Context, deleteData bool) (result UninstallResult, retErr error) {
	store, err := openStoreHandles(ctx, issue.root)
	if err != nil {
		return UninstallResult{}, err
	}
	defer func() { retErr = errors.Join(retErr, store.Close()) }()
	err = store.Recover(ctx)
	current, ok := errors.AsType[*MissingResourceError](err)
	if !ok {
		if err != nil {
			return UninstallResult{}, err
		}
		return UninstallResult{}, ErrTransactionConflict
	}
	if !reflect.DeepEqual(current.record, issue.record) ||
		errors.Is(current.cause, ErrMissingEntry) != errors.Is(issue.cause, ErrMissingEntry) {
		return UninstallResult{}, ErrTransactionConflict
	}
	if err := store.catalog.Replace([]catalog.Record{current.record}); err != nil {
		return UninstallResult{}, err
	}
	return store.UninstallWithHostCleanup(ctx, current.record, deleteData)
}

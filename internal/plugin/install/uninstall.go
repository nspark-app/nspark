package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	// uninstallStagingPrefix 是卸载提交后暂存残留的固定前缀。
	// 提交点把整个插件目录重命名到 staging 下，使 Catalog 扫描不再看到它；
	// 恢复阶段只清理带合法事务 ID 的这一前缀目录，不触碰其他暂存内容。
	uninstallStagingPrefix = "nspark-uninstall-"
	// pluginDataDirname 是按插件 ID 隔离的持久化数据目录。
	pluginDataDirname = "plugin-data"
	// pluginTempDirname 是按插件 ID 隔离的临时数据目录；卸载可无条件清理。
	pluginTempDirname = "plugin-temp"
)

// UninstallResult 是一次卸载提交的结果。
//
// Committed 为 true 表示插件目录已原子移出 Catalog 可见根；此时即使同时
// 返回 error，也只表示收尾清理失败，插件不会重新出现在列表。
type UninstallResult struct {
	Committed bool
}

// Uninstall 移除指定插件的已安装文件与 current 记录，默认不触碰插件数据。
//
// expected 必须是调用方明确读取的完整 Catalog 记录；内存快照或磁盘 current
// 发生任何变化都会返回冲突。提交点是把整个插件目录原子重命名到
// staging/nspark-uninstall-<transactionID>：重命名前失败保留完整插件，重命名
// 后即使删除残留失败也不会留下没有 current 的插件目录。清理失败会阻塞后续
// 写入并要求重启恢复；恢复流程重新验证暂存名并删除残留。
//
// 本方法不读取或执行清单、入口或辅助程序，也不删除 plugin-data；它不提供
// OS 级隔离或跨资源事务保证。
func (s *Store) Uninstall(ctx context.Context, expected catalog.Record) (UninstallResult, error) {
	return s.uninstall(ctx, expected, nil)
}

func (s *Store) uninstall(ctx context.Context, expected catalog.Record,
	cleanup *uninstallCleanupJournal,
) (UninstallResult, error) {
	if s == nil || s.opsLock == nil || s.catalog == nil {
		return UninstallResult{}, ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return UninstallResult{}, err
	}
	defer release()

	if err := s.checkWritable(); err != nil {
		return UninstallResult{}, err
	}
	if s.root == nil {
		return UninstallResult{}, ErrStoreClosed
	}
	if err := ctx.Err(); err != nil {
		return UninstallResult{}, err
	}

	canonicalExpected, err := canonicalRecord(expected)
	if err != nil {
		return UninstallResult{}, err
	}
	id := canonicalExpected.Manifest.ID
	currentSnapshot, ok := s.Lookup(id)
	if !ok {
		return UninstallResult{}, ErrPluginNotInstalled
	}
	if !reflect.DeepEqual(currentSnapshot, canonicalExpected) {
		return UninstallResult{}, fmt.Errorf("%w: in-memory record changed", ErrTransactionConflict)
	}
	if err := checkBundleRoot(ctx, s.rootPath); err != nil {
		return UninstallResult{}, err
	}
	if _, err := s.requireCurrent(ctx, canonicalExpected); err != nil {
		return UninstallResult{}, err
	}
	if err := s.verifyUninstallPaths(ctx, canonicalExpected); err != nil {
		return UninstallResult{}, err
	}
	if cleanup != nil {
		if err := s.discardUninstallCleanupsForPlugin(ctx, id); err != nil {
			return UninstallResult{}, err
		}
	}
	// 重命名不能落在被外部替换成链接或重解析点的 staging 父目录上。
	if err := s.requireUninstallStagingDir(); err != nil {
		return UninstallResult{}, err
	}

	staging := uninstallStagingPrefix + canonicalExpected.TransactionID
	if err := validateUninstallStagingLogical(stagingDirname + "/" + staging); err != nil {
		return UninstallResult{}, err
	}
	exists, err := s.pathExists(stagingDirname + "/" + staging)
	if err != nil {
		return UninstallResult{}, fmt.Errorf("install: inspect uninstall staging: %w", err)
	}
	if exists {
		return UninstallResult{}, fmt.Errorf("%w: uninstall staging %q already exists",
			ErrTransactionConflict, stagingDirname+"/"+staging)
	}
	if err := ctx.Err(); err != nil {
		return UninstallResult{}, err
	}
	if cleanup != nil {
		cleanup.Record = canonicalExpected.Clone()
		if err := s.writeUninstallCleanup(*cleanup); err != nil {
			return UninstallResult{}, err
		}
		if err := ctx.Err(); err != nil {
			if cleanupErr := s.discardUninstallCleanup(canonicalExpected.TransactionID); cleanupErr != nil {
				s.markNeedsRecovery()
				return UninstallResult{}, &CommitError{
					State: CommitNotCommitted,
					Err:   errors.Join(err, cleanupErr),
				}
			}
			return UninstallResult{}, err
		}
	}

	renameErr := s.ops.rename(s.root, id, stagingDirname+"/"+staging)
	if renameErr != nil {
		sourceExists, sourceErr := s.pathExists(id)
		stagingExists, stagingErr := s.pathExists(stagingDirname + "/" + staging)
		switch {
		case sourceErr == nil && stagingErr == nil && stagingExists && !sourceExists:
			// 重命名原语可能实际完成但返回错误；观察到目标目录后按已提交收尾。
			return s.finishUninstalled(canonicalExpected, staging,
				fmt.Errorf("rename plugin directory: %w", renameErr), cleanup != nil)
		case sourceErr == nil && stagingErr == nil && sourceExists && !stagingExists:
			if cleanup != nil {
				if cleanupErr := s.discardUninstallCleanup(canonicalExpected.TransactionID); cleanupErr != nil {
					s.markNeedsRecovery()
					return UninstallResult{}, &CommitError{
						State: CommitUncertain,
						Err:   errors.Join(ErrUncertainCommit, fmt.Errorf("rename plugin directory: %w", renameErr), cleanupErr),
					}
				}
			}
			return UninstallResult{}, &CommitError{
				State: CommitNotCommitted,
				Err:   fmt.Errorf("rename plugin directory: %w", renameErr),
			}
		default:
			cause := fmt.Errorf("rename plugin directory: %w", renameErr)
			if sourceErr != nil {
				cause = errors.Join(cause, fmt.Errorf("observe plugin directory: %w", sourceErr))
			}
			if stagingErr != nil {
				cause = errors.Join(cause, fmt.Errorf("observe uninstall staging: %w", stagingErr))
			}
			s.markNeedsRecovery()

			return UninstallResult{}, &CommitError{
				State: CommitUncertain, Err: errors.Join(ErrUncertainCommit, cause),
			}
		}
	}

	return s.finishUninstalled(canonicalExpected, staging, nil, cleanup != nil)
}

// RemovePluginData 按插件 ID 删除安装根下的持久化数据目录。
//
// 只接受合法插件 ID，并且只删除 plugin-data/<id> 直属目录；目录不存在视为
// 成功。安装文件、暂存目录与其它插件的数据都不在本次删除范围。调用方应先
// 完成卸载再决定是否删除数据，避免删除后卸载失败造成“数据已丢、插件仍在”。
//
// 本方法不读取或执行清单、入口或辅助程序，也不提供 OS 级隔离或跨资源事务保证。
func (s *Store) RemovePluginData(ctx context.Context, id string) error {
	return s.removePluginData(ctx, id, nil)
}

// ClearInstalledPluginData 在同一把操作锁内核对管理页所见记录并清除持久数据。
// 卸载后的清理另走 RemovePluginData，此时已没有可供核对的 current。
func (s *Store) ClearInstalledPluginData(ctx context.Context, expected catalog.Record) error {
	return s.removePluginData(ctx, expected.Manifest.ID, &expected)
}

func (s *Store) removePluginData(ctx context.Context, id string, expected *catalog.Record) error {
	if s == nil || s.opsLock == nil || s.catalog == nil {
		return ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !manifest.ValidID(id) {
		return fmt.Errorf("%w: invalid plugin id", ErrInvalidMetadata)
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := s.checkWritable(); err != nil {
		return err
	}
	if s.storage == nil {
		return ErrStoreClosed
	}
	if expected != nil {
		current, ok := s.Lookup(id)
		if !ok || !reflect.DeepEqual(current, *expected) {
			return ErrTransactionConflict
		}
		if err := checkBundleRoot(ctx, s.rootPath); err != nil {
			return err
		}
		if _, err := s.requireCurrent(ctx, current); err != nil {
			return err
		}
	}
	return s.storage.RemovePluginData(ctx, id)
}

// RemovePluginTemp 按插件 ID 删除安装根下的临时数据目录。
//
// 临时数据与持久化数据分属不同目录：卸载始终可以清理临时数据，而持久化
// 数据只在用户显式选择时删除。目录不存在视为成功。
func (s *Store) RemovePluginTemp(ctx context.Context, id string) error {
	if s == nil || s.opsLock == nil || s.catalog == nil {
		return ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !manifest.ValidID(id) {
		return fmt.Errorf("%w: invalid plugin id", ErrInvalidMetadata)
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()

	if err := s.checkWritable(); err != nil {
		return err
	}
	if s.storage == nil {
		return ErrStoreClosed
	}
	return s.storage.RemovePluginTemp(ctx, id)
}

// verifyUninstallPaths 只确认待删除目录身份，不读取清单或入口内容。
//
// 卸载必须允许损坏版本被移除，但绝不能跟随链接或重解析点删到安装根之外。
func (s *Store) verifyUninstallPaths(ctx context.Context, record catalog.Record) error {
	expected, err := catalog.VersionDirectory(record.Manifest.ID, record.Manifest.Version, record.TransactionID)
	if err != nil {
		return err
	}
	if record.Directory != expected {
		return fmt.Errorf("%w: directory %q, want %q", ErrInvalidMetadata, record.Directory, expected)
	}

	return checkBundleDirectories(ctx, s.root, record.Directory)
}

// finishUninstalled 更新内存快照并清理已移出 Catalog 的插件目录。
//
// 提交点已通过重命名到达，任何清理失败都不能回滚为“仍已安装”；此时保留
// 暂存残留、阻塞写入，交给 Recover 重新验证并清理。
func (s *Store) finishUninstalled(record catalog.Record, staging string, cause error, persistCleanup bool) (UninstallResult, error) {
	result := UninstallResult{Committed: true}
	var errs []error
	if cause != nil {
		errs = append(errs, cause)
	}
	cleanupCommitted := !persistCleanup
	if persistCleanup {
		if err := s.markUninstallCommitted(record); err != nil {
			s.markNeedsRecovery()
			errs = append(errs, err)
		} else {
			cleanupCommitted = true
		}
	}

	records := slices.DeleteFunc(s.catalog.Snapshot(), func(candidate catalog.Record) bool {
		return candidate.Manifest.ID == record.Manifest.ID
	})
	if err := s.catalog.Replace(records); err != nil {
		s.markNeedsRecovery()
		errs = append(errs, fmt.Errorf("update catalog snapshot: %w", err))
	}
	if cleanupCommitted {
		if err := s.removeUninstallStaging(stagingDirname + "/" + staging); err != nil {
			s.markNeedsRecovery()
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return result, &CommitError{State: CommitPublished, Committed: true, Err: errors.Join(errs...)}
	}

	return result, nil
}

// removeUninstallStaging 删除已验证命名的卸载暂存目录。
func (s *Store) removeUninstallStaging(logical string) error {
	if err := validateUninstallStagingLogical(logical); err != nil {
		return err
	}
	if err := s.ops.removeAll(s.root, logical); err != nil {
		return fmt.Errorf("%w: remove %q: %w", ErrCleanup, logical, err)
	}

	return nil
}

// validateUninstallStagingLogical 确认路径是 staging 直属的卸载暂存目录。
func validateUninstallStagingLogical(logical string) error {
	prefix := stagingDirname + "/"
	if !strings.HasPrefix(logical, prefix) {
		return fmt.Errorf("%w: uninstall staging %q must be under %q", ErrInvalidMetadata, logical, stagingDirname)
	}
	name := strings.TrimPrefix(logical, prefix)
	if name == "" || containsSeparator(name) {
		return fmt.Errorf("%w: uninstall staging %q must be a direct child", ErrInvalidMetadata, logical)
	}
	tx, ok := strings.CutPrefix(name, uninstallStagingPrefix)
	if !ok || !isTransactionID(tx) {
		return fmt.Errorf("%w: uninstall staging %q has invalid name", ErrInvalidMetadata, logical)
	}

	return nil
}

// requireUninstallStagingDir 确认 staging 父目录仍是普通目录。
//
// 卸载与恢复都会在这里写删内容；先拒绝链接或 Windows 重解析点，避免把
// 外部目标当成安装根内的暂存目录。
func (s *Store) requireUninstallStagingDir() error {
	info, err := s.root.Lstat(stagingDirname)
	if err != nil {
		return fmt.Errorf("install: stat staging directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || iconPathUnsafe(info) || !info.IsDir() {
		return fmt.Errorf("%w: staging %q is not a real directory", ErrUnsafeMetadata, stagingDirname)
	}

	return nil
}

// recoverUninstallStaging 清理已提交但未删除完成的卸载残留。
//
// 只删除命名完整合法的直属目录；未知文件、其他暂存和带链接的目录保留并
// 返回恢复错误，避免按前缀猜测删除内容。卸载残留不影响 Catalog 可见性，
// 但清理失败会让 Store 保持待恢复状态，直到重启后重试成功。
func (s *Store) recoverUninstallStaging(ctx context.Context) error {
	if err := s.requireUninstallStagingDir(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil // 尚未创建 staging 的安装根没有卸载残留
		}

		return fmt.Errorf("%w: %w", ErrRecovery, err)
	}
	entries, err := readDirLimited(s.root, stagingDirname, maxMetadataEntries)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: scan uninstall staging: %w", ErrRecovery, err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if _, ok := strings.CutPrefix(name, uninstallStagingPrefix); !ok {
			continue
		}
		logical := stagingDirname + "/" + name
		if err := validateUninstallStagingLogical(logical); err != nil {
			// 不以卸载前缀删除命名不完整的目录，保留未知证据。
			continue
		}
		local, err := localizeLogical(logical)
		if err != nil {
			return fmt.Errorf("%w: uninstall staging %q: %w", ErrRecovery, logical, err)
		}
		info, err := s.root.Lstat(local)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: inspect uninstall staging %q: %w", ErrRecovery, logical, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || iconPathUnsafe(info) || !info.IsDir() {
			return fmt.Errorf("%w: uninstall staging %q is not a real directory", ErrRecovery, logical)
		}
		if err := s.removeUninstallStaging(logical); err != nil {
			return fmt.Errorf("%w: %w", ErrRecovery, err)
		}
	}

	return nil
}

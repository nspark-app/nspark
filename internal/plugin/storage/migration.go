package storage

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sync"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const migrationDirectoryPrefix = ".nspark-migration-"

var (
	// ErrMigrationClosed 表示临时迁移数据代次已经关闭。
	ErrMigrationClosed = errors.New("plugin storage: migration is closed")
	// ErrMigrationCommit 表示数据代次交换失败且当前数据仍需由调用方确认。
	ErrMigrationCommit = errors.New("plugin storage: migration commit failed")
)

// DataMigration 是一个插件数据临时代次。
//
// PrepareMigration 会锁住源插件的所有写入，并将现有目录复制到同一数据根下
// 的隐藏临时目录。迁移运行时只能拿到临时 Registry；Commit 成功后临时目录
// 原子换入源目录，失败则尽量恢复旧目录。该对象不跨进程提供 OS 级事务保证。
type DataMigration struct {
	mu sync.Mutex

	source      *Registry
	target      *Registry
	plugin      *Plugin
	tempName    string
	backupName  string
	hasSource   bool
	sourceMoved bool
	closed      bool
	committed   bool
}

// PrepareMigration 创建指定插件的数据临时代次，并锁住源空间。
func (r *Registry) PrepareMigration(ctx context.Context, id string) (*DataMigration, error) {
	if r == nil || !manifest.ValidID(id) {
		return nil, ErrInvalidPluginID
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	plugin, err := r.Plugin(id)
	if err != nil {
		return nil, err
	}

	// 源 Registry 的读锁贯穿代次生命周期，避免 Close 关闭数据根后仍交换目录。
	r.mu.RLock()
	if r.closed || r.root == nil {
		r.mu.RUnlock()
		return nil, ErrClosed
	}
	plugin.mu.Lock()
	if err := ctx.Err(); err != nil {
		plugin.mu.Unlock()
		r.mu.RUnlock()
		return nil, err
	}

	sourceRoot := r.root
	tempName := migrationDirectoryPrefix + rand.Text()
	if err := sourceRoot.Mkdir(tempName, 0o700); err != nil {
		plugin.mu.Unlock()
		r.mu.RUnlock()
		return nil, fmt.Errorf("plugin storage: create migration directory: %w", err)
	}
	cleanup := func(cause error) (*DataMigration, error) {
		removeErr := sourceRoot.RemoveAll(tempName)
		plugin.mu.Unlock()
		r.mu.RUnlock()
		return nil, errors.Join(cause, removeErr)
	}

	targetRoot, err := sourceRoot.OpenRoot(tempName)
	if err != nil {
		return cleanup(fmt.Errorf("plugin storage: open migration directory: %w", err))
	}
	target := newRegistry(targetRoot)
	if err := clonePluginData(ctx, sourceRoot, targetRoot, id); err != nil {
		_ = target.Close()
		return cleanup(err)
	}

	_, statErr := sourceRoot.Lstat(id)
	hasSource := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		_ = target.Close()
		return cleanup(fmt.Errorf("plugin storage: inspect migration source: %w", statErr))
	}

	return &DataMigration{
		source: r, target: target, plugin: plugin, tempName: tempName,
		backupName: tempName + "-backup", hasSource: hasSource,
	}, nil
}

// Plugin 返回迁移临时代次中的插件存储对象。
func (m *DataMigration) Plugin() (*Plugin, error) {
	if m == nil {
		return nil, ErrMigrationClosed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.target == nil {
		return nil, ErrMigrationClosed
	}

	return m.target.Plugin(m.plugin.id)
}

// Commit 将迁移后的插件数据目录交换为当前代次。
//
// Committed 为 true 时交换点已经到达；此后清理失败只能保留诊断残留，不能
// 把新数据目录误报为旧数据。Committed 为 false 时会尝试恢复旧目录。
func (m *DataMigration) Commit(ctx context.Context) (result DataMigrationResult, retErr error) {
	if m == nil {
		return DataMigrationResult{}, ErrMigrationClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return DataMigrationResult{}, ErrMigrationClosed
	}
	if m.committed {
		return DataMigrationResult{Committed: true}, nil
	}
	if err := ctx.Err(); err != nil {
		return DataMigrationResult{}, err
	}

	if err := m.target.Close(); err != nil {
		return DataMigrationResult{}, errors.Join(ErrMigrationCommit, err)
	}
	m.target = nil
	root := m.source.root
	oldName := m.plugin.id
	tempID := m.tempName + "/" + oldName
	if err := ctx.Err(); err != nil {
		return DataMigrationResult{}, err
	}
	if m.hasSource {
		if err := root.Rename(oldName, m.backupName); err != nil {
			return DataMigrationResult{}, errors.Join(ErrMigrationCommit, fmt.Errorf("move old data: %w", err))
		}
		m.sourceMoved = true
	}
	if err := root.Rename(tempID, oldName); err != nil {
		var restoreErr error
		if m.sourceMoved {
			restoreErr = root.Rename(m.backupName, oldName)
			if restoreErr == nil {
				m.sourceMoved = false
			}
		}
		return DataMigrationResult{}, errors.Join(ErrMigrationCommit, fmt.Errorf("publish migrated data: %w", err), restoreErr)
	}
	m.committed = true

	return DataMigrationResult{Committed: true}, nil
}

// DataMigrationResult 表示迁移数据目录交换点是否已到达。
type DataMigrationResult struct {
	Committed bool
}

// Finalize 删除旧数据备份与临时目录，并释放迁移期间持有的锁。
func (m *DataMigration) Finalize() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	if !m.committed {
		return ErrMigrationCommit
	}
	var errs []error
	if m.sourceMoved {
		if err := m.source.root.RemoveAll(m.backupName); err != nil {
			errs = append(errs, fmt.Errorf("remove old data backup: %w", err))
		}
	}
	if err := m.source.root.RemoveAll(m.tempName); err != nil {
		errs = append(errs, fmt.Errorf("remove migration directory: %w", err))
	}
	if len(errs) > 0 {
		return errors.Join(append([]error{ErrMigrationCommit}, errs...)...)
	}
	m.releaseLocked()

	return nil
}

// Rollback 恢复迁移前的数据目录；只能在代码版本尚未提交时调用。
func (m *DataMigration) Rollback() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	if !m.committed {
		return m.closeUncommittedLocked()
	}
	var errs []error
	if err := m.source.root.RemoveAll(m.plugin.id); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("remove migrated data: %w", err))
	}
	if m.sourceMoved {
		if err := m.source.root.Rename(m.backupName, m.plugin.id); err != nil {
			errs = append(errs, fmt.Errorf("restore old data: %w", err))
		} else {
			m.sourceMoved = false
		}
	}
	if err := m.source.root.RemoveAll(m.tempName); err != nil {
		errs = append(errs, fmt.Errorf("remove migration directory: %w", err))
	}
	if len(errs) > 0 {
		return errors.Join(append([]error{ErrMigrationCommit}, errs...)...)
	}
	m.releaseLocked()

	return nil
}

// Close 放弃未提交的临时代次；已提交代次重复关闭安全。
func (m *DataMigration) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	if m.committed {
		return m.finalizeLocked()
	}
	return m.closeUncommittedLocked()
}

// closeUncommittedLocked 释放尚未交换的数据代次。
func (m *DataMigration) closeUncommittedLocked() error {
	var errs []error
	if m.target != nil {
		if err := m.target.Close(); err != nil {
			errs = append(errs, err)
		}
		m.target = nil
	}
	if err := m.source.root.RemoveAll(m.tempName); err != nil {
		errs = append(errs, fmt.Errorf("plugin storage: remove migration directory: %w", err))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	m.releaseLocked()

	return nil
}

// rollbackLocked 恢复已交换但尚未最终确认的数据代次。
func (m *DataMigration) rollbackLocked() error {
	var errs []error
	if err := m.source.root.RemoveAll(m.plugin.id); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("remove migrated data: %w", err))
	}
	if m.sourceMoved {
		if err := m.source.root.Rename(m.backupName, m.plugin.id); err != nil {
			errs = append(errs, fmt.Errorf("restore old data: %w", err))
		} else {
			m.sourceMoved = false
		}
	}
	if err := m.source.root.RemoveAll(m.tempName); err != nil {
		errs = append(errs, fmt.Errorf("remove migration directory: %w", err))
	}
	if len(errs) > 0 {
		return errors.Join(append([]error{ErrMigrationCommit}, errs...)...)
	}
	m.releaseLocked()

	return nil
}

// finalizeLocked 提交后清理证据并释放迁移锁。
func (m *DataMigration) finalizeLocked() error {
	var errs []error
	if m.sourceMoved {
		if err := m.source.root.RemoveAll(m.backupName); err != nil {
			errs = append(errs, fmt.Errorf("remove old data backup: %w", err))
		}
	}
	if err := m.source.root.RemoveAll(m.tempName); err != nil {
		errs = append(errs, fmt.Errorf("remove migration directory: %w", err))
	}
	if len(errs) > 0 {
		return errors.Join(append([]error{ErrMigrationCommit}, errs...)...)
	}
	m.releaseLocked()

	return nil
}

// releaseLocked 释放源插件锁和 Registry 读锁；调用方必须持有 m.mu。
func (m *DataMigration) releaseLocked() {
	m.closed = true
	m.plugin.mu.Unlock()
	m.source.mu.RUnlock()
}

// clonePluginData 复制指定插件的完整持久化目录，不只复制当前 KV 文件。
func clonePluginData(ctx context.Context, source, target *os.Root, id string) error {
	info, err := source.Lstat(id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("plugin storage: inspect migration source: %w", err)
	}
	if unsafeFileInfo(info) || !info.IsDir() {
		return ErrUnsafeEntry
	}
	return cloneDataPath(ctx, source, target, id, id)
}

// cloneDataPath 通过 os.Root 逐目录复制，避免把路径边界交给普通字符串拼接。
func cloneDataPath(ctx context.Context, source, target *os.Root, sourcePath, targetPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := source.Lstat(sourcePath)
	if err != nil {
		return err
	}
	if unsafeFileInfo(info) {
		return ErrUnsafeEntry
	}
	if info.IsDir() {
		if err := target.Mkdir(targetPath, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		directory, err := source.Open(sourcePath)
		if err != nil {
			return err
		}
		entries, readErr := directory.ReadDir(-1)
		closeErr := directory.Close()
		if err := errors.Join(readErr, closeErr); err != nil {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if name == "" || name == "." || name == ".." {
				return ErrUnsafeEntry
			}
			if err := cloneDataPath(ctx, source, target,
				path.Join(sourcePath, name), path.Join(targetPath, name)); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return ErrUnsafeEntry
	}
	input, err := source.Open(sourcePath)
	if err != nil {
		return err
	}
	output, err := target.OpenFile(targetPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		_ = input.Close()
		return err
	}
	_, copyErr := io.Copy(output, input)
	syncErr := output.Sync()
	closeOutputErr := output.Close()
	closeInputErr := input.Close()
	return errors.Join(copyErr, syncErr, closeOutputErr, closeInputErr)
}

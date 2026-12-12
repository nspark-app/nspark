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
	"strings"
	"sync"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const migrationDirectoryPrefix = ".nspark-migration-"

var (
	// ErrMigrationClosed 表示临时迁移数据代次已经关闭。
	ErrMigrationClosed = errors.New("plugin storage: migration is closed")
	// ErrMigrationCommit 表示数据代次交换失败且当前数据仍需由调用方确认。
	ErrMigrationCommit = errors.New("plugin storage: migration commit failed")
	// ErrMigrationRecovery 表示迁移恢复证据不足以安全完成或回滚。
	ErrMigrationRecovery = errors.New("plugin storage: migration recovery failed")
)

// MigrationDescriptor 是安装日志引用的数据迁移目录。
//
// 字段只接受 PrepareMigration 生成的单级隐藏目录名；恢复时不会把调用方
// 提供的路径直接拼接到宿主文件系统，而是先在 Registry 的固定数据根内校验。
type MigrationDescriptor struct {
	PluginID           string
	TemporaryDirectory string
	BackupDirectory    string
	HasSource          bool
}

// MigrationRecoveryAction 指定启动恢复时要保留的代码与数据状态。
type MigrationRecoveryAction string

const (
	// MigrationRollback 保留迁移前的数据，供旧代码继续使用。
	MigrationRollback MigrationRecoveryAction = "rollback"
	// MigrationComplete 保留迁移后的数据，供新代码继续使用。
	MigrationComplete MigrationRecoveryAction = "complete"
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

// Descriptor 返回可写入安装事务日志的迁移目录描述。
func (m *DataMigration) Descriptor() (MigrationDescriptor, error) {
	if m == nil {
		return MigrationDescriptor{}, ErrMigrationClosed
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return MigrationDescriptor{}, ErrMigrationClosed
	}

	return MigrationDescriptor{
		PluginID:           m.plugin.id,
		TemporaryDirectory: m.tempName,
		BackupDirectory:    m.backupName,
		HasSource:          m.hasSource,
	}, nil
}

// IsPreparedBy 判断代次是否由给定 Registry 创建且尚未移交或关闭。
func (m *DataMigration) IsPreparedBy(registry *Registry) bool {
	if m == nil || registry == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	return !m.closed && m.source == registry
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
		return cleanup(errors.Join(err, target.Close()))
	}

	_, statErr := sourceRoot.Lstat(id)
	hasSource := statErr == nil
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return cleanup(errors.Join(
			fmt.Errorf("plugin storage: inspect migration source: %w", statErr), target.Close()))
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
	if _, err := m.target.root.Lstat(m.plugin.id); errors.Is(err, fs.ErrNotExist) {
		if err := m.target.root.Mkdir(m.plugin.id, 0o700); err != nil {
			return DataMigrationResult{}, errors.Join(ErrMigrationCommit,
				fmt.Errorf("create empty migrated data: %w", err))
		}
	} else if err != nil {
		return DataMigrationResult{}, errors.Join(ErrMigrationCommit,
			fmt.Errorf("inspect migrated data: %w", err))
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

// RecoverMigration 按安装日志恢复一个未完成的数据迁移。
//
// MigrationRollback 只保留迁移前目录，MigrationComplete 尝试把临时代次发布
// 为当前目录。两种操作都只处理日志中绑定的单级目录，并在证据矛盾时返回
// 错误保留现场；本方法不提供跨进程锁以外的断电一致性承诺。
func (r *Registry) RecoverMigration(ctx context.Context, descriptor MigrationDescriptor,
	action MigrationRecoveryAction,
) error {
	if r == nil || !manifest.ValidID(descriptor.PluginID) {
		return ErrInvalidPluginID
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateMigrationDescriptor(descriptor); err != nil {
		return err
	}
	if action != MigrationRollback && action != MigrationComplete {
		return fmt.Errorf("%w: unknown recovery action %q", ErrMigrationRecovery, action)
	}

	plugin, err := r.Plugin(descriptor.PluginID)
	if err != nil {
		return err
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.closed || r.root == nil {
		return ErrClosed
	}
	plugin.mu.Lock()
	defer plugin.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	if action == MigrationRollback {
		return recoverMigrationRollback(ctx, r.root, descriptor)
	}

	return recoverMigrationComplete(ctx, r.root, descriptor)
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

// ReleaseForRecovery 释放进程内锁但保留迁移现场，交由安装日志恢复。
//
// 只应在安装事务已写入日志且代码 current 状态无法确认时调用；它不提交、不
// 回滚、不删除任何目录，也不提供跨进程文件系统事务保证。
func (m *DataMigration) ReleaseForRecovery() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	if m.target != nil {
		if err := m.target.Close(); err != nil {
			m.target = nil
			m.releaseAfterErrorLocked()
			return err
		}
		m.target = nil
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
		return m.rollbackUncommittedLocked()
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
	return m.rollbackUncommittedLocked()
}

// rollbackUncommittedLocked 清理尚未完成提交的代次，并在旧目录已移走时恢复它。
func (m *DataMigration) rollbackUncommittedLocked() error {
	var errs []error
	if m.target != nil {
		if err := m.target.Close(); err != nil {
			errs = append(errs, err)
		}
		m.target = nil
	}
	if m.sourceMoved {
		if err := m.source.root.Rename(m.backupName, m.plugin.id); err != nil {
			errs = append(errs, fmt.Errorf("plugin storage: restore old data: %w", err))
		} else {
			m.sourceMoved = false
		}
	}
	if err := m.source.root.RemoveAll(m.tempName); err != nil {
		errs = append(errs, fmt.Errorf("plugin storage: remove migration directory: %w", err))
	}
	if len(errs) > 0 {
		m.releaseAfterErrorLocked()
		return errors.Join(errs...)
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
		m.releaseAfterErrorLocked()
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

// releaseAfterErrorLocked 放弃进程内锁并把未清理证据交给安装恢复协议。
//
// 失败现场可能仍需稍后恢复；继续持有 Registry 锁会阻塞 Store.Close，而关闭
// 又是释放进程资源和重新启动恢复的前置条件，因此错误路径必须释放锁。
func (m *DataMigration) releaseAfterErrorLocked() {
	if m.closed {
		return
	}
	m.closed = true
	m.plugin.mu.Unlock()
	m.source.mu.RUnlock()
}

// ValidateMigrationDescriptor 校验安装日志中的迁移目录描述。
func ValidateMigrationDescriptor(descriptor MigrationDescriptor) error {
	if !manifest.ValidID(descriptor.PluginID) {
		return ErrInvalidPluginID
	}
	if !validMigrationDirectory(descriptor.TemporaryDirectory) ||
		descriptor.BackupDirectory != descriptor.TemporaryDirectory+"-backup" {
		return fmt.Errorf("%w: invalid migration directories", ErrMigrationRecovery)
	}

	return nil
}

// validMigrationDirectory 判断迁移目录是否为 PrepareMigration 生成的单级名称。
func validMigrationDirectory(name string) bool {
	const randomLength = 26
	if !strings.HasPrefix(name, migrationDirectoryPrefix) {
		return false
	}
	randomPart := strings.TrimPrefix(name, migrationDirectoryPrefix)
	if len(randomPart) != randomLength {
		return false
	}
	for i := 0; i < len(randomPart); i++ {
		c := randomPart[i]
		if (c < 'A' || c > 'Z') && (c < '2' || c > '7') {
			return false
		}
	}

	return true
}

// recoverMigrationRollback 将旧数据恢复为当前插件目录。
func recoverMigrationRollback(ctx context.Context, root *os.Root, descriptor MigrationDescriptor) error {
	temporaryExists, err := migrationDirectoryExists(root, descriptor.TemporaryDirectory)
	if err != nil {
		return err
	}
	backupExists, err := migrationDirectoryExists(root, descriptor.BackupDirectory)
	if err != nil {
		return err
	}
	pluginExists, err := migrationDirectoryExists(root, descriptor.PluginID)
	if err != nil {
		return err
	}
	if !temporaryExists && !backupExists {
		if descriptor.HasSource {
			if !pluginExists {
				return errors.Join(ErrMigrationRecovery, errors.New("original data is missing"))
			}
			return nil
		}
		if pluginExists {
			if err := root.RemoveAll(descriptor.PluginID); err != nil {
				return errors.Join(ErrMigrationRecovery, fmt.Errorf("remove data without source: %w", err))
			}
		}
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if backupExists {
		if pluginExists {
			if err := root.RemoveAll(descriptor.PluginID); err != nil {
				return errors.Join(ErrMigrationRecovery,
					fmt.Errorf("remove migrated data: %w", err))
			}
		}
		if err := root.Rename(descriptor.BackupDirectory, descriptor.PluginID); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("restore old data: %w", err))
		}
	} else if !descriptor.HasSource && pluginExists {
		if err := root.RemoveAll(descriptor.PluginID); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("remove data without source: %w", err))
		}
	}
	if temporaryExists {
		if err := root.RemoveAll(descriptor.TemporaryDirectory); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("remove migration directory: %w", err))
		}
	}

	return nil
}

// recoverMigrationComplete 将迁移后的数据恢复为当前插件目录。
func recoverMigrationComplete(ctx context.Context, root *os.Root, descriptor MigrationDescriptor) error {
	temporaryExists, err := migrationDirectoryExists(root, descriptor.TemporaryDirectory)
	if err != nil {
		return err
	}
	backupExists, err := migrationDirectoryExists(root, descriptor.BackupDirectory)
	if err != nil {
		return err
	}
	pluginExists, err := migrationDirectoryExists(root, descriptor.PluginID)
	if err != nil {
		return err
	}
	temporaryPluginExists := false
	if temporaryExists {
		temporaryPluginExists, err = migrationChildDirectoryExists(root,
			descriptor.TemporaryDirectory, descriptor.PluginID)
		if err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	switch {
	case backupExists && pluginExists:
		// 迁移目录已经发布，旧备份只待清理。
	case backupExists && temporaryPluginExists && !pluginExists:
		if err := root.Rename(descriptor.TemporaryDirectory+"/"+descriptor.PluginID,
			descriptor.PluginID); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("publish migrated data: %w", err))
		}
		pluginExists = true
	case !backupExists && temporaryPluginExists && pluginExists:
		// 源目录仍在且临时代次也在；按新代码权威状态先保存源再发布。
		if err := root.Rename(descriptor.PluginID, descriptor.BackupDirectory); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("move old data: %w", err))
		}
		backupExists = true
		if err := root.Rename(descriptor.TemporaryDirectory+"/"+descriptor.PluginID,
			descriptor.PluginID); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("publish migrated data: %w", err))
		}
		pluginExists = true
	case !backupExists && temporaryPluginExists && !pluginExists:
		if err := root.Rename(descriptor.TemporaryDirectory+"/"+descriptor.PluginID,
			descriptor.PluginID); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("publish migrated data: %w", err))
		}
		pluginExists = true
	case !temporaryExists && !backupExists && !pluginExists:
		if descriptor.HasSource {
			return errors.Join(ErrMigrationRecovery, errors.New("migration evidence is missing"))
		}
		return nil
	case !temporaryPluginExists && !backupExists && pluginExists:
		// 目标目录存在且清理证据已消失，视为已完成的幂等恢复。
	default:
		return errors.Join(ErrMigrationRecovery, errors.New("migration evidence is contradictory"))
	}

	if !pluginExists {
		return errors.Join(ErrMigrationRecovery, errors.New("migrated data is not published"))
	}
	if backupExists {
		if err := root.RemoveAll(descriptor.BackupDirectory); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("remove old data backup: %w", err))
		}
	}
	if temporaryExists {
		if err := root.RemoveAll(descriptor.TemporaryDirectory); err != nil {
			return errors.Join(ErrMigrationRecovery, fmt.Errorf("remove migration directory: %w", err))
		}
	}

	return nil
}

// migrationDirectoryExists 判断固定数据根下的迁移目录是普通目录、缺失或异常。
func migrationDirectoryExists(root *os.Root, name string) (bool, error) {
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: inspect %q: %w", ErrMigrationRecovery, name, err)
	}
	if unsafeFileInfo(info) || !info.IsDir() {
		return false, fmt.Errorf("%w: %q is not a real directory", ErrMigrationRecovery, name)
	}

	return true, nil
}

// migrationChildDirectoryExists 判断迁移临时根内的插件目录。
func migrationChildDirectoryExists(root *os.Root, temporary, pluginID string) (exists bool, retErr error) {
	temporaryRoot, err := root.OpenRoot(temporary)
	if err != nil {
		return false, fmt.Errorf("%w: open %q: %w", ErrMigrationRecovery, temporary, err)
	}
	defer func() {
		retErr = errors.Join(retErr, temporaryRoot.Close())
	}()

	return migrationDirectoryExists(temporaryRoot, pluginID)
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
		return errors.Join(err, input.Close())
	}
	_, copyErr := io.Copy(output, input)
	syncErr := output.Sync()
	closeOutputErr := output.Close()
	closeInputErr := input.Close()
	return errors.Join(copyErr, syncErr, closeOutputErr, closeInputErr)
}

package install

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

// 安装根内的固定名称与工程边界。
//
// 这些数值是本模块对元数据读取、目录扫描和事务数量的保守输入上限，用于
// 拒绝明显异常的磁盘内容；它们不是插件包体积、版本数量或用户数据的最终
// 产品配额。超限一律返回错误，绝不发布半份快照或按模式删除内容。
const (
	storeLockFilename   = ".store.lock"
	stagingDirname      = "staging"
	versionsDirname     = "versions"
	transactionsDirname = "transactions"
	currentFilename     = "current.json"

	// maxMetadataFileBytes 是单份 current.json 或事务日志的字节上限（1 MiB）。
	maxMetadataFileBytes = 1 << 20
	// maxMetadataEntries 是单次目录扫描的条目上限。
	maxMetadataEntries = 4096
	// maxJournals 是单次恢复处理的事务日志数量上限。
	maxJournals = 1024
	// maxStagingEntries 是提交前同步暂存文件时的条目上限。
	maxStagingEntries = 10000
)

var (
	// ErrInvalidRoot 表示安装根不是已存在的绝对普通目录，或锁文件形态不合法。
	ErrInvalidRoot = errors.New("install: invalid store root")
	// ErrUnsupportedPlatform 表示当前平台没有实现 Store 所需的文件锁与替换原语。
	ErrUnsupportedPlatform = errors.New("install: store is unsupported on this platform")
	// ErrStoreLocked 表示安装根已被另一个写入 Store 持有。
	ErrStoreLocked = errors.New("install: store is locked by another writer")
	// ErrStoreClosed 表示 Store 已关闭，不能再执行写入操作。
	ErrStoreClosed = errors.New("install: store is closed")
	// ErrNeedsRecovery 表示上一次提交结果不确定或清理失败，必须先恢复。
	ErrNeedsRecovery = errors.New("install: store requires recovery before further writes")
	// ErrForeignPrepared 表示 Prepared 不是由当前 Store 准备，或来源不可信。
	ErrForeignPrepared = errors.New("install: prepared does not belong to this store")
	// ErrPreparedClosed 表示 Prepared 已关闭、已提交或已转移所有权。
	ErrPreparedClosed = errors.New("install: prepared is closed or no longer owns staging")
	// ErrTransactionConflict 表示调用方的预期事务或完整记录与当前引用不一致。
	ErrTransactionConflict = errors.New("install: expected transaction id does not match current")
	// ErrVersionExists 表示同一插件版本已安装，拒绝静默覆盖。
	ErrVersionExists = errors.New("install: plugin version is already installed")
	// ErrManifestMismatch 表示提交前复核的暂存清单与 Prepare 预览不一致。
	ErrManifestMismatch = errors.New("install: staged manifest no longer matches preview")
	// ErrInvalidJournal 表示事务日志 JSON、字段或路径身份不合法。
	ErrInvalidJournal = errors.New("install: invalid transaction journal")
	// ErrInvalidMetadata 表示 current 或日志的结构与路径身份不合法。
	ErrInvalidMetadata = errors.New("install: invalid store metadata")
	// ErrUnsafeMetadata 表示元数据或版本目录是符号链接/特殊文件。
	ErrUnsafeMetadata = errors.New("install: store metadata is not a regular file or directory")
	// ErrMetadataLimit 表示元数据字节数、目录条目或事务数量超过工程上限。
	ErrMetadataLimit = errors.New("install: store metadata exceeds engineering limit")
	// ErrRecovery 表示启动恢复无法在不猜测的前提下继续。
	ErrRecovery = errors.New("install: store recovery failed")
	// ErrUncertainCommit 表示无法确定 current 是否已经发布。
	ErrUncertainCommit = errors.New("install: commit result is uncertain")
	// ErrDataMigrationUnavailable 表示更新需要迁移，但调用方未提供本 Store 的有效迁移代次。
	ErrDataMigrationUnavailable = errors.New("install: data migration is not available")
	// ErrUnexpectedDataMigration 表示数据 schema 未升级却传入迁移代次。
	ErrUnexpectedDataMigration = errors.New("install: unexpected data migration")
)

// CommitState 描述安装或启用状态提交在发布点前后的确定状态。
type CommitState string

const (
	// CommitNotCommitted 表示确定未发布；状态临时文件收尾失败时仍可能需要恢复。
	CommitNotCommitted CommitState = "not_committed"
	// CommitUncertain 表示无法确定提交点是否到达，或回滚未完成；必须恢复。
	CommitUncertain CommitState = "uncertain"
	// CommitPublished 表示 current 已指向本事务目标，提交点已经到达。
	CommitPublished CommitState = "published"
)

// CommitResult 是一次安装或启用状态提交的结果。
//
// Committed 为 true 表示 current 已发布到本次目标；此时即使同时返回 error，
// 也不代表完全回滚。false 只表示未确认发布，不排除 CommitUncertain；调用方
// 应取出 *CommitError 判断提交状态。同值启用状态请求返回记录和 false，不发生写入。
type CommitResult struct {
	Record    catalog.Record
	Committed bool
}

// CommitError 是带提交状态的错误，保留底层错误供 errors.Is/As 继续判断。
type CommitError struct {
	// State 是提交点前后的确定状态。
	State CommitState
	// Committed 与 CommitResult.Committed 语义一致。
	Committed bool
	// Err 是底层原因，可能是多个错误的 errors.Join 结果。
	Err error
}

// Error 实现 error 接口。
func (e *CommitError) Error() string {
	if e == nil {
		return "install: <nil commit error>"
	}
	message := "install: commit " + string(e.State)
	if e.Committed {
		message += " (published)"
	}
	if e.Err == nil {
		return message
	}

	return message + ": " + e.Err.Error()
}

// Unwrap 返回底层错误，供 errors.Is/As 继续判断。
func (e *CommitError) Unwrap() error {
	if e == nil {
		return nil
	}

	return e.Err
}

// preparedState 描述 Prepared 当前持有的暂存所有权。
type preparedState uint8

const (
	// preparedNew 表示 Prepared 仍独占暂存目录，可提交或关闭。
	preparedNew preparedState = iota
	// preparedCommitted 表示提交点已到达，重复提交返回原结果。
	preparedCommitted
	// preparedTransferred 表示暂存目录已转移为版本目录，提交尚未确认。
	preparedTransferred
	// preparedFailed 表示提交点前失败且本事务内容已回收。
	preparedFailed
	// preparedUncertain 表示状态不确定或回滚未完成，等待恢复。
	preparedUncertain
	// preparedClosed 表示调用方已关闭暂存，不能再提交。
	preparedClosed
	// preparedCleanupOnly 表示准备失败但删除未完成，只允许 Close 重试。
	preparedCleanupOnly
)

// Store 是安装根的唯一写入者与内存目录视图。
//
// Store 持有 os.Root、进程级写入锁和 catalog 快照；修改操作通过 opsLock
// 串行且等待时可取消，读取快照不等待磁盘 I/O。它不授予权限、不执行插件、
// 默认 Commit 不迁移用户数据；显式的 CommitWithDataMigration 只提交调用方
// 已准备的数据代次，不执行迁移入口，也不提供 OS 级沙箱或断电一致性保证。
type Store struct {
	root     *os.Root
	rootPath string
	lockFile *os.File
	catalog  *catalog.Catalog
	ops      storeOperations
	storage  *pluginstorage.Registry

	opsLock chan struct{}

	mu            sync.Mutex
	closed        bool
	needsRecovery bool
}

// OpenStore 打开或创建安装根内的 Store。
//
// root 必须是调用方显式给出的、已存在的绝对普通目录。OpenStore 会创建
// staging 目录与 .store.lock，取得进程持有的独占文件锁，然后先恢复事务再
// 加载 Catalog。第二个写入 Store 会因文件锁冲突失败；进程终止后锁由 OS
// 释放。非 Windows 平台返回 ErrUnsupportedPlatform。
func OpenStore(ctx context.Context, root string) (*Store, error) {
	store, err := openStoreHandles(ctx, root)
	if err != nil {
		return nil, err
	}
	if err := store.Recover(ctx); err != nil {
		return nil, errors.Join(err, store.Close())
	}

	return store, nil
}

// 未完成恢复的句柄只供包内复核，不能交给安装器或运行时。
func openStoreHandles(ctx context.Context, root string) (*Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if !storeLockSupported() {
		return nil, ErrUnsupportedPlatform
	}

	rootPath, err := validateStoreRoot(root)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	lockFile, err := openStoreLock(rootPath)
	if err != nil {
		return nil, err
	}

	rootHandle, err := os.OpenRoot(rootPath)
	if err != nil {
		closeErr := closeStoreLock(lockFile)

		return nil, errors.Join(fmt.Errorf("%w: open root: %w", ErrInvalidRoot, err), closeErr)
	}

	store := &Store{
		root:     rootHandle,
		rootPath: rootPath,
		lockFile: lockFile,
		catalog:  catalog.New(),
		ops:      defaultStoreOperations(),
		opsLock:  make(chan struct{}, 1),
	}
	if err := store.ensureStagingDir(); err != nil {
		_ = store.closeHandles()

		return nil, err
	}
	store.storage, err = pluginstorage.Open(rootPath)
	if err != nil {
		_ = store.closeHandles()

		return nil, err
	}
	return store, nil
}

// Prepare 在 Store 固定的 staging 父目录中准备插件包。
//
// 本方法只固定暂存父目录并调用包级 Prepare，不递归调用自身。成功后返回的
// Prepared 记录本 Store 所有权、来源文件名与逻辑暂存路径；只有本 Store 的
// Commit 能转移成功准备的目录。错误与非 nil Prepared 并存时只可 Close 重试，
// 调用方不能丢弃该 owner 或把未验证内容交给 Commit。
func (s *Store) Prepare(ctx context.Context, filename string, policy Policy) (*Prepared, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	if policy.Source.Kind != "" || policy.Source.Name != "" {
		if err := catalog.ValidateSource(policy.Source); err != nil {
			return nil, err
		}
	}
	if err := s.ensureStagingDir(); err != nil {
		return nil, err
	}

	stagingParent := filepath.Join(s.rootPath, stagingDirname)
	prepared, prepareErr := Prepare(ctx, filename, stagingParent, policy)
	if prepared == nil {
		return nil, prepareErr
	}

	// 错误返回也必须绑定同一 owner；cleanup-only 状态仍由 Commit 明确拒绝。
	prepared.owner = s
	prepared.source = policy.Source
	if prepared.source.Kind == "" && prepared.source.Name == "" {
		prepared.source = catalog.Source{Kind: catalog.SourceLocal, Name: filepath.Base(filename)}
	}
	if err := catalog.ValidateSource(prepared.source); err != nil {
		prepared.state = preparedCleanupOnly
		prepared.value = manifest.Manifest{}
		closeErr := prepared.Close()
		if closeErr == nil {
			return nil, errors.Join(prepareErr, err)
		}

		return prepared, errors.Join(prepareErr, err, closeErr)
	}
	rel, err := filepath.Rel(s.rootPath, prepared.Directory())
	if err == nil {
		prepared.staging = filepath.ToSlash(rel)
		err = validateStagingLogical(prepared.staging)
	}
	if err != nil {
		prepared.state = preparedCleanupOnly
		prepared.value = manifest.Manifest{}
		closeErr := prepared.Close()
		if closeErr == nil {
			return nil, errors.Join(prepareErr, fmt.Errorf("install: bind staging path: %w", err))
		}

		return prepared, errors.Join(prepareErr, fmt.Errorf("install: bind staging path: %w", err), closeErr)
	}

	return prepared, prepareErr
}

// Commit 把 Prepared 的暂存目录提交为版本并发布 current。
//
// expectedTransactionID 为空只允许首次安装；更新必须提供调用方确认时取得
// 的当前 transaction ID，不一致返回 ErrTransactionConflict 且保持原状态。
// 同版本重复安装返回 ErrVersionExists。提交成功后 current 是权威事实：
// 返回 Committed=true；此后即使清理日志失败也只返回带状态的错误，不删除
// 当前引用的版本。相同 Prepared 在同一 Store 上重复提交返回原结果。
func (s *Store) Commit(ctx context.Context, prepared *Prepared, expectedTransactionID string) (CommitResult, error) {
	return s.commit(ctx, prepared, expectedTransactionID, nil)
}

// CommitWithDataMigration 将已准备的数据代次纳入安装事务恢复日志。
//
// 只有由本 Store 的插件 Registry 创建的 migration 才能提交。校验通过后，
// migration 所有权转交给本次提交；任一未提交路径会尝试回滚，current 发布
// 后则先完成数据代次清理，再删除安装日志。调用方仍须先关闭旧运行会话、等待
// 写入结束并在迁移入口成功后才能调用本方法。校验拒绝时仍由调用方关闭它。
func (s *Store) CommitWithDataMigration(ctx context.Context, prepared *Prepared,
	expectedTransactionID string, migration *pluginstorage.DataMigration,
) (CommitResult, error) {
	if migration == nil {
		return CommitResult{}, ErrDataMigrationUnavailable
	}
	if s == nil || s.storage == nil || !migration.IsPreparedBy(s.storage) {
		return CommitResult{}, ErrDataMigrationUnavailable
	}
	return s.commit(ctx, prepared, expectedTransactionID, migration)
}

func (s *Store) commit(ctx context.Context, prepared *Prepared, expectedTransactionID string,
	migration *pluginstorage.DataMigration,
) (result CommitResult, retErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	migrationFinished := false
	defer func() {
		if migration == nil || migrationFinished {
			return
		}
		retErr = errors.Join(retErr, migration.Rollback())
	}()

	release, err := s.acquire(ctx)
	if err != nil {
		return CommitResult{}, err
	}
	defer release()

	if prepared == nil {
		return CommitResult{}, fmt.Errorf("%w: nil prepared", ErrForeignPrepared)
	}

	prepared.mu.Lock()
	defer prepared.mu.Unlock()

	if prepared.owner != s {
		return CommitResult{}, ErrForeignPrepared
	}
	// 已成功提交的同一 Prepared 直接返回原结果，不产生第二版本。
	if prepared.state == preparedCommitted {
		result := prepared.result
		result.Record = result.Record.Clone()

		return result, prepared.commitErr
	}
	if prepared.state != preparedNew || prepared.dir == "" {
		return CommitResult{}, ErrPreparedClosed
	}
	if err := s.checkWritable(); err != nil {
		return CommitResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return CommitResult{}, err
	}

	// 1. 复核实际暂存清单与预览一致，并确认入口/图标是普通文件。
	parsed, err := s.revalidatePrepared(prepared)
	if err != nil {
		return CommitResult{}, err
	}
	id := parsed.ID
	if err := validateSingleSegment(id); err != nil {
		return CommitResult{}, err
	}

	// 2. 读取当前引用并核对调用方 expected ID。
	current, hasCurrent, err := s.readCurrent(id)
	if err != nil {
		return CommitResult{}, fmt.Errorf("install: read current: %w", err)
	}
	if expectedTransactionID == "" {
		if hasCurrent {
			return CommitResult{}, fmt.Errorf("%w: current transaction %q exists",
				ErrTransactionConflict, current.TransactionID)
		}
	} else {
		got := ""
		if hasCurrent {
			got = current.TransactionID
		}
		if !hasCurrent || got != expectedTransactionID {
			return CommitResult{}, fmt.Errorf("%w: expected %q, current %q",
				ErrTransactionConflict, expectedTransactionID, got)
		}
	}

	// 3. 同版本重复安装拒绝，不静默覆盖。
	if hasCurrent && current.Manifest.Version == parsed.Version {
		return CommitResult{}, fmt.Errorf("%w: %s", ErrVersionExists, parsed.Version)
	}
	var migrationLog *dataMigrationJournal
	if hasCurrent {
		plan, err := manifest.PlanMigration(current.Manifest, parsed)
		if err != nil {
			return CommitResult{}, err
		}
		if plan.Required {
			if migration == nil {
				return CommitResult{}, ErrDataMigrationUnavailable
			}
			descriptor, err := migration.Descriptor()
			if err != nil {
				return CommitResult{}, err
			}
			if descriptor.PluginID != id {
				return CommitResult{}, errors.Join(ErrDataMigrationUnavailable,
					fmt.Errorf("migration plugin %q does not match %q", descriptor.PluginID, id))
			}
			migrationLog = &dataMigrationJournal{
				PluginID:           descriptor.PluginID,
				FromSchemaVersion:  plan.FromVersion,
				ToSchemaVersion:    plan.ToVersion,
				TemporaryDirectory: descriptor.TemporaryDirectory,
				BackupDirectory:    descriptor.BackupDirectory,
				HasSource:          descriptor.HasSource,
			}
		} else if migration != nil {
			return CommitResult{}, ErrUnexpectedDataMigration
		}
	} else if migration != nil {
		return CommitResult{}, ErrUnexpectedDataMigration
	}
	installed, err := s.versionInstalled(id, parsed.Version)
	if err != nil {
		return CommitResult{}, fmt.Errorf("install: scan versions: %w", err)
	}
	if installed {
		return CommitResult{}, fmt.Errorf("%w: %s", ErrVersionExists, parsed.Version)
	}

	// 4. 同步暂存普通文件；失败只影响本事务，current 不变。
	if err := s.ops.syncTree(ctx, s.root, prepared.staging); err != nil {
		return CommitResult{}, &CommitError{State: CommitNotCommitted, Err: err}
	}
	if err := ctx.Err(); err != nil {
		return CommitResult{}, &CommitError{State: CommitNotCommitted, Err: err}
	}

	// 5. 生成事务 ID、目标 Record 与事务日志。
	tx, err := s.newTransactionID(id, parsed.Version)
	if err != nil {
		return CommitResult{}, err
	}
	directory, err := catalog.VersionDirectory(id, parsed.Version, tx)
	if err != nil {
		return CommitResult{}, err
	}
	// 首次安装默认启用并可在确认后进入搜索；更新保留用户当前的启用状态。
	// 启用只允许之后打开插件，不授予能力，也不代表代码可信。
	enabled := true
	if hasCurrent {
		enabled = current.Enabled
	}
	record := catalog.Record{
		FormatVersion: catalog.RecordFormatVersion,
		TransactionID: tx,
		Directory:     directory,
		Enabled:       enabled,
		Source:        prepared.source,
		Manifest:      parsed.Clone(),
	}
	if _, err := catalog.Encode(record); err != nil {
		return CommitResult{}, fmt.Errorf("install: invalid commit record: %w", err)
	}

	previousTx := ""
	var previousRecord *catalog.Record
	if hasCurrent {
		previousTx = current.TransactionID
		previous := current.Clone()
		previousRecord = &previous
	}
	journal := transactionJournal{
		FormatVersion:         journalFormatVersion,
		TransactionID:         tx,
		PreviousTransactionID: previousTx,
		PreviousRecord:        previousRecord,
		Staging:               prepared.staging,
		Record:                record,
		DataMigration:         migrationLog,
	}
	journalData, err := encodeJournal(journal)
	if err != nil {
		return CommitResult{}, err
	}

	if err := s.ensurePluginDirs(id); err != nil {
		return CommitResult{}, &CommitError{State: CommitNotCommitted, Err: err}
	}

	// 6. 写入有界事务日志并 Sync；它是恢复的唯一指令来源。
	journalLogical := id + "/" + transactionsDirname + "/" + tx + ".json"
	if err := s.ops.writeFile(s.root, journalLogical, journalData); err != nil {
		return s.failBeforeTransfer(prepared, journalLogical, fmt.Errorf("write journal: %w", err))
	}
	if err := ctx.Err(); err != nil {
		return s.failBeforeTransfer(prepared, journalLogical, err)
	}

	// 7. 将暂存目录重命名为独占版本目录；成功后 Prepared 不再拥有该目录。
	if err := s.ops.rename(s.root, prepared.staging, directory); err != nil {
		// 重命名报错但实际已转移时，不能把版本目录遗留为未知内容。
		transferred, checkErr := s.transferObserved(prepared.staging, directory)
		if checkErr != nil {
			// 连暂存/目标状态都无法判断：保留日志与版本，禁止后续写入。
			prepared.dir = ""
			prepared.staging = ""
			prepared.state = preparedUncertain
			s.markNeedsRecovery()

			return CommitResult{}, &CommitError{
				State:     CommitUncertain,
				Committed: false,
				Err: errors.Join(ErrUncertainCommit,
					fmt.Errorf("move staged version: %w", err), checkErr),
			}
		}
		if transferred {
			prepared.dir = ""
			prepared.state = preparedTransferred

			return s.rollbackAfterTransferWithMigration(prepared, record, journalLogical, migration, &migrationFinished,
				fmt.Errorf("move staged version: %w", err))
		}

		return s.failBeforeTransfer(prepared, journalLogical, fmt.Errorf("move staged version: %w", err))
	}
	prepared.dir = ""
	prepared.state = preparedTransferred
	rollbackTransfer := func(cause error) (CommitResult, error) {
		return s.rollbackAfterTransferWithMigration(prepared, record, journalLogical, migration,
			&migrationFinished, cause)
	}

	if migration != nil {
		if err := ctx.Err(); err != nil {
			return rollbackTransfer(err)
		}
		if _, err := migration.Commit(ctx); err != nil {
			return rollbackTransfer(fmt.Errorf("commit migrated data: %w", err))
		}
	}

	if err := ctx.Err(); err != nil {
		return rollbackTransfer(err)
	}

	// 8. 同目录写入 current 临时文件、Sync、Close，再由平台原语替换。
	currentData, err := catalog.Encode(record)
	if err != nil {
		return rollbackTransfer(err)
	}
	tempLogical := id + "/" + currentFilename + "." + tx + ".tmp"
	if err := s.ops.writeFile(s.root, tempLogical, currentData); err != nil {
		return rollbackTransfer(fmt.Errorf("write current temp: %w", err))
	}
	if err := ctx.Err(); err != nil {
		return rollbackTransfer(err)
	}

	// 9. 发布 current；这是本轮无数据迁移事务的提交点。
	replaceErr := s.ops.replace(s.root, tempLogical, id+"/"+currentFilename)
	if replaceErr != nil {
		// 替换报错时不能猜测：重新读取 current，并比较完整记录判断提交点。
		// 事务 ID 不是内容认证；同一 ID 但清单、来源或启用状态不同仍属不确定。
		observed, ok, readErr := s.readCurrent(id)
		targetObserved := readErr == nil && ok && reflect.DeepEqual(observed, record)
		previousObserved := readErr == nil &&
			((!hasCurrent && previousTx == "" && !ok) ||
				(hasCurrent && ok && reflect.DeepEqual(observed, current)))
		switch {
		case targetObserved:
			migrationFinished = true
			return s.finishCommitted(prepared, record, journalLogical, tempLogical, migration,
				fmt.Errorf("publish current: %w", replaceErr))
		case previousObserved:
			return rollbackTransfer(
				fmt.Errorf("publish current: %w", replaceErr))
		default:
			prepared.dir = ""
			prepared.staging = ""
			prepared.state = preparedUncertain
			s.markNeedsRecovery()
			cause := fmt.Errorf("publish current: %w", replaceErr)
			if readErr != nil {
				cause = errors.Join(cause, fmt.Errorf("observe current: %w", readErr))
			}
			if migration != nil {
				migrationFinished = true
				if err := migration.ReleaseForRecovery(); err != nil {
					cause = errors.Join(cause, fmt.Errorf("release migration for recovery: %w", err))
				}
			}

			return CommitResult{}, &CommitError{
				State:     CommitUncertain,
				Committed: false,
				Err:       errors.Join(ErrUncertainCommit, cause),
			}
		}
	}

	migrationFinished = true
	return s.finishCommitted(prepared, record, journalLogical, tempLogical, migration, nil)
}

// Recover 扫描已验证的事务日志并恢复启动状态。
//
// 只有完整解析且路径身份绑定成功的事务日志才能指挥清理；未知文件、损坏
// current、范围不合法或矛盾记录一律返回错误并保留证据，绝不按模式删除。
// 恢复成功后重新加载 Catalog 并解除写入阻塞。
func (s *Store) Recover(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()

	if err := s.checkOpen(); err != nil {
		return err
	}
	if err := s.recoverLocked(ctx); err != nil {
		return err
	}

	s.mu.Lock()
	s.needsRecovery = false
	s.mu.Unlock()

	return nil
}

// Lookup 返回指定插件的记录深复制；不等待磁盘 I/O。
func (s *Store) Lookup(id string) (catalog.Record, bool) {
	if s == nil || s.catalog == nil {
		return catalog.Record{}, false
	}

	return s.catalog.Lookup(id)
}

// Snapshot 返回按插件 ID 排序的记录深复制快照；不等待磁盘 I/O。
func (s *Store) Snapshot() []catalog.Record {
	if s == nil || s.catalog == nil {
		return nil
	}

	return s.catalog.Snapshot()
}

// PluginStorage 返回与安装生命周期共用根目录的插件数据空间。
func (s *Store) PluginStorage(id string) (*pluginstorage.Plugin, error) {
	if s == nil || s.storage == nil {
		return nil, ErrStoreClosed
	}
	return s.storage.Plugin(id)
}

// PrepareDataMigration 为当前插件创建受安装事务约束的数据临时代次。
//
// expectedTransactionID 必须与 Store 当前快照一致；数据 Registry 会在返回前
// 等待已有写入结束并持有该插件的写入屏障。调用方必须在迁移完成、回滚或恢复
// 证据交接后关闭返回对象，不得把它用于其它插件或其它 Store。
func (s *Store) PrepareDataMigration(ctx context.Context, id, expectedTransactionID string) (*pluginstorage.DataMigration, error) {
	if s == nil || s.storage == nil {
		return nil, ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := s.checkWritable(); err != nil {
		return nil, err
	}
	if expectedTransactionID == "" {
		return nil, ErrTransactionConflict
	}
	record, ok := s.Lookup(id)
	if !ok || record.TransactionID != expectedTransactionID {
		return nil, ErrTransactionConflict
	}

	return s.storage.PrepareMigration(ctx, id)
}

// Close 释放写入锁并关闭安装根句柄。
//
// 已提交或仍由调用方持有的 Prepared 不会被删除；重复调用返回 nil。Close
// 会等待正在执行的修改操作结束。
func (s *Store) Close() error {
	if s == nil {
		return nil
	}

	release, err := s.acquire(context.Background())
	if err != nil {
		return err
	}
	defer release()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()

		return nil
	}
	s.closed = true
	s.mu.Unlock()

	return s.closeHandles()
}

// acquire 取得可取消的写入串行令牌。
func (s *Store) acquire(ctx context.Context) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}

	select {
	case s.opsLock <- struct{}{}:
		return func() { <-s.opsLock }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// checkWritable 确认 Store 未关闭且没有待恢复的不确定状态。
func (s *Store) checkWritable() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return ErrStoreClosed
	}
	if s.needsRecovery {
		return ErrNeedsRecovery
	}

	return nil
}

// checkOpen 只确认 Store 未关闭，供 Recover 使用。
func (s *Store) checkOpen() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return ErrStoreClosed
	}

	return nil
}

// markNeedsRecovery 阻止后续写入，直到 Recover 成功。
func (s *Store) markNeedsRecovery() {
	s.mu.Lock()
	s.needsRecovery = true
	s.mu.Unlock()
}

// closeHandles 释放文件锁与安装根句柄；失败时返回组合错误。
func (s *Store) closeHandles() error {
	var errs []error
	if s.storage != nil {
		if err := s.storage.Close(); err != nil {
			errs = append(errs, fmt.Errorf("install: close plugin storage: %w", err))
		}
		s.storage = nil
	}
	if s.root != nil {
		if err := s.root.Close(); err != nil {
			errs = append(errs, fmt.Errorf("install: close store root: %w", err))
		}
		s.root = nil
	}
	if s.lockFile != nil {
		if err := closeStoreLock(s.lockFile); err != nil {
			errs = append(errs, fmt.Errorf("install: close store lock: %w", err))
		}
		s.lockFile = nil
	}

	return errors.Join(errs...)
}

// revalidatePrepared 在提交前重新读取暂存清单和资源。
//
// 调用方信任暂存父目录由宿主控制，但这里仍确认实际清单与预览一致、元数据
// 不是符号链接，并复用 Prepare 的资源规则。
func (s *Store) revalidatePrepared(prepared *Prepared) (manifest.Manifest, error) {
	if prepared.staging == "" {
		return manifest.Manifest{}, ErrPreparedClosed
	}
	if err := validateStagingLogical(prepared.staging); err != nil {
		return manifest.Manifest{}, err
	}

	local, err := localizeLogical(prepared.staging)
	if err != nil {
		return manifest.Manifest{}, err
	}
	info, err := s.root.Lstat(local)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("install: stat staging: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return manifest.Manifest{}, fmt.Errorf("%w: staging %q is not a real directory", ErrUnsafeMetadata, prepared.staging)
	}

	stagingRoot, err := s.root.OpenRoot(local)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("install: open staging root: %w", err)
	}
	defer func() { _ = stagingRoot.Close() }()

	data, err := readMetadataFile(stagingRoot, manifest.Filename)
	if err != nil {
		return manifest.Manifest{}, err
	}
	parsed, err := manifest.Parse(data)
	if err != nil {
		return manifest.Manifest{}, err
	}
	if !reflect.DeepEqual(parsed, prepared.value) {
		return manifest.Manifest{}, fmt.Errorf("%w: %q", ErrManifestMismatch, prepared.staging)
	}
	if err := verifyResourceNoSymlink(stagingRoot, parsed.Entry, true, ErrMissingEntry, ErrInvalidEntry); err != nil {
		return manifest.Manifest{}, err
	}
	if parsed.Icon != "" {
		if err := verifyResourceNoSymlink(stagingRoot, parsed.Icon, false, ErrMissingIcon, ErrMissingIcon); err != nil {
			return manifest.Manifest{}, err
		}
	}
	for _, process := range parsed.Processes {
		if err := verifyProcess(stagingRoot, process); err != nil {
			return manifest.Manifest{}, err
		}
	}

	return parsed, nil
}

// failBeforeTransfer 回收提交点前的本次尝试内容。
//
// 事务日志删除成功时 Prepared 仍拥有暂存目录，调用方可重试或 Close；日志
// 删除失败时保留证据并交出所有权，等待 Recover 处理。
func (s *Store) failBeforeTransfer(prepared *Prepared, journalLogical string, cause error) (CommitResult, error) {
	var cleanupErr error
	if journalLogical != "" {
		cleanupErr = s.ops.remove(s.root, journalLogical)
	}
	if cleanupErr != nil {
		s.markNeedsRecovery()
		prepared.dir = ""
		prepared.staging = ""
		prepared.state = preparedUncertain

		return CommitResult{}, &CommitError{
			State:     CommitUncertain,
			Committed: false,
			Err:       errors.Join(ErrUncertainCommit, cause, cleanupErr),
		}
	}

	return CommitResult{}, &CommitError{State: CommitNotCommitted, Committed: false, Err: cause}
}

// rollbackAfterTransfer 在目录已经转移、提交点尚未到达时回收本事务内容。
//
// 事务日志最后删除：只要前面的版本/暂存/临时文件清理失败，就保留日志供
// Recover 重试，而不是留下无法追踪的目录。
func (s *Store) rollbackAfterTransfer(prepared *Prepared, record catalog.Record, journalLogical string, cause error) (CommitResult, error) {
	var cleanupErrs []error
	if err := s.removeTempFile(record.Manifest.ID, record.TransactionID); err != nil {
		cleanupErrs = append(cleanupErrs, err)
	}
	if err := s.removeVersionDir(record); err != nil {
		cleanupErrs = append(cleanupErrs, err)
	}
	if err := s.removeStaging(prepared.staging); err != nil {
		cleanupErrs = append(cleanupErrs, err)
	}
	if len(cleanupErrs) == 0 {
		if err := s.ops.remove(s.root, journalLogical); err != nil {
			cleanupErrs = append(cleanupErrs, err)
		}
	}

	prepared.dir = ""
	prepared.staging = ""
	if len(cleanupErrs) > 0 {
		prepared.state = preparedUncertain
		s.markNeedsRecovery()

		return CommitResult{}, &CommitError{
			State:     CommitUncertain,
			Committed: false,
			Err:       errors.Join(append([]error{ErrUncertainCommit, cause}, cleanupErrs...)...),
		}
	}

	prepared.state = preparedFailed

	return CommitResult{}, &CommitError{State: CommitNotCommitted, Committed: false, Err: cause}
}

// rollbackAfterTransferWithMigration 恢复数据后才清理代码版本和日志。
//
// 数据恢复失败时保留整个事务证据，让启动 Recover 根据 current 决定方向，
// 避免删掉唯一能关联代码与数据代次的日志。
func (s *Store) rollbackAfterTransferWithMigration(prepared *Prepared, record catalog.Record,
	journalLogical string, migration *pluginstorage.DataMigration, migrationFinished *bool, cause error,
) (CommitResult, error) {
	if migration != nil {
		*migrationFinished = true
		if err := migration.Rollback(); err != nil {
			prepared.dir = ""
			prepared.staging = ""
			prepared.state = preparedUncertain
			s.markNeedsRecovery()

			return CommitResult{}, &CommitError{
				State: CommitUncertain,
				Err:   errors.Join(ErrUncertainCommit, cause, fmt.Errorf("rollback migrated data: %w", err)),
			}
		}
	}

	return s.rollbackAfterTransfer(prepared, record, journalLogical, cause)
}

// finishCommitted 在提交点到达后更新内存快照并清理本事务日志。
//
// 清理失败不改变 Committed=true，也不删除当前引用的版本；Store 进入待恢复
// 状态，后续写入被拒绝，直到 Recover 成功。
func (s *Store) finishCommitted(prepared *Prepared, record catalog.Record, journalLogical, tempLogical string,
	migration *pluginstorage.DataMigration, cause error,
) (CommitResult, error) {
	prepared.dir = ""
	prepared.staging = ""
	prepared.state = preparedCommitted

	result := CommitResult{Record: record.Clone(), Committed: true}
	prepared.result = result
	// 返回给调用方的记录与 Prepared 保存的原结果互不共享切片。
	result.Record = result.Record.Clone()
	prepared.commitErr = nil

	var errs []error
	if cause != nil {
		errs = append(errs, cause)
	}
	migrationFinalizeFailed := false
	if migration != nil {
		if err := migration.Finalize(); err != nil {
			s.markNeedsRecovery()
			migrationFinalizeFailed = true
			errs = append(errs, fmt.Errorf("finalize migrated data: %w", err))
		}
	}
	if err := s.publishSnapshot(record); err != nil {
		s.markNeedsRecovery()
		errs = append(errs, fmt.Errorf("update catalog snapshot: %w", err))
	}
	if err := s.ops.remove(s.root, tempLogical); err != nil {
		s.markNeedsRecovery()
		errs = append(errs, fmt.Errorf("remove current temp: %w", err))
	}
	if !migrationFinalizeFailed {
		if err := s.ops.remove(s.root, journalLogical); err != nil {
			s.markNeedsRecovery()
			errs = append(errs, fmt.Errorf("remove journal: %w", err))
		}
	}
	if len(errs) > 0 {
		commitErr := &CommitError{State: CommitPublished, Committed: true, Err: errors.Join(errs...)}
		prepared.commitErr = commitErr

		return result, commitErr
	}

	return result, nil
}

// publishSnapshot 在内存目录中替换或追加一条记录。
func (s *Store) publishSnapshot(record catalog.Record) error {
	records := s.catalog.Snapshot()
	replaced := false
	for i := range records {
		if records[i].Manifest.ID == record.Manifest.ID {
			records[i] = record.Clone()
			replaced = true

			break
		}
	}
	if !replaced {
		records = append(records, record.Clone())
	}

	return s.catalog.Replace(records)
}

// newTransactionID 生成未与现有日志或版本目录冲突的 26 位 Base32 事务 ID。
func (s *Store) newTransactionID(id, version string) (string, error) {
	for range 8 {
		tx := rand.Text()
		if !isTransactionID(tx) {
			return "", fmt.Errorf("install: unexpected transaction id %q", tx)
		}

		journalLogical := id + "/" + transactionsDirname + "/" + tx + ".json"
		exists, err := s.pathExists(journalLogical)
		if err != nil {
			return "", err
		}
		if exists {
			continue
		}

		directory, err := catalog.VersionDirectory(id, version, tx)
		if err != nil {
			return "", err
		}
		exists, err = s.pathExists(directory)
		if err != nil {
			return "", err
		}
		if exists {
			continue
		}

		return tx, nil
	}

	return "", errors.New("install: could not allocate a unique transaction id")
}

// transferObserved 判断暂存目录是否已不存在而目标版本目录已出现。
//
// 用于处理重命名原语“实际完成但返回错误”的边界，避免把已转移目录当成
// 未知内容遗留；无法判断时返回错误而不是猜测。
func (s *Store) transferObserved(stagingLogical, directory string) (bool, error) {
	stagingExists, err := s.pathExists(stagingLogical)
	if err != nil {
		return false, err
	}
	if stagingExists {
		return false, nil
	}

	return s.pathExists(directory)
}

// pathExists 报告安装根内路径是否存在；其他 stat 错误原样返回。
func (s *Store) pathExists(logical string) (bool, error) {
	local, err := localizeLogical(logical)
	if err != nil {
		return false, err
	}
	if _, err := s.root.Lstat(local); err == nil {
		return true, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}

	return false, nil
}

// versionInstalled 判断版本目录中是否已有同版本记录，避免重复版本。
func (s *Store) versionInstalled(id, version string) (bool, error) {
	logical := id + "/" + versionsDirname
	local, err := localizeLogical(logical)
	if err != nil {
		return false, err
	}
	info, err := s.root.Lstat(local)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return false, fmt.Errorf("%w: %q is not a real directory", ErrUnsafeMetadata, logical)
	}

	entries, err := readDirLimited(s.root, logical, maxMetadataEntries)
	if err != nil {
		return false, err
	}
	prefix := version + "-"
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("%w: version entry %q is a symlink", ErrUnsafeMetadata, entry.Name())
		}
		name := entry.Name()
		if strings.HasPrefix(name, prefix) && isTransactionID(strings.TrimPrefix(name, prefix)) {
			return true, nil
		}
	}

	return false, nil
}

// ensurePluginDirs 创建并确认插件、版本和事务目录都是普通目录。
func (s *Store) ensurePluginDirs(id string) error {
	for _, logical := range []string{
		id,
		id + "/" + versionsDirname,
		id + "/" + transactionsDirname,
	} {
		local, err := localizeLogical(logical)
		if err != nil {
			return err
		}
		if err := s.root.MkdirAll(local, 0o755); err != nil {
			return fmt.Errorf("install: create %q: %w", logical, err)
		}

		info, err := s.root.Lstat(local)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%w: %q is not a real directory", ErrUnsafeMetadata, logical)
		}
	}

	return nil
}

// ensureStagingDir 创建并确认安装根的 staging 普通目录。
func (s *Store) ensureStagingDir() error {
	if err := s.root.MkdirAll(stagingDirname, 0o755); err != nil {
		return fmt.Errorf("%w: create staging directory: %w", ErrInvalidRoot, err)
	}

	info, err := s.root.Lstat(stagingDirname)
	if err != nil {
		return fmt.Errorf("%w: stat staging directory: %w", ErrInvalidRoot, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: staging %q is not a real directory", ErrUnsafeMetadata, stagingDirname)
	}

	return nil
}

// validateStoreRoot 确认安装根是已存在的绝对普通目录。
func validateStoreRoot(root string) (string, error) {
	if root == "" || !filepath.IsAbs(root) {
		return "", fmt.Errorf("%w: %q must be an absolute path", ErrInvalidRoot, root)
	}

	clean := filepath.Clean(root)
	info, err := os.Lstat(clean)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %w", ErrInvalidRoot, clean, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("%w: %q must be a directory, not a symlink or file", ErrInvalidRoot, clean)
	}

	return clean, nil
}

// openStoreLock 打开安装根的锁文件并取得独占进程锁。
func openStoreLock(rootPath string) (*os.File, error) {
	lockPath := filepath.Join(rootPath, storeLockFilename)
	if info, err := os.Lstat(lockPath); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%w: %q is not a regular file", ErrInvalidRoot, lockPath)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: stat lock file: %w", ErrInvalidRoot, err)
	}

	file, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("install: open lock file: %w", err)
	}
	if err := lockStoreFile(file); err != nil {
		closeErr := file.Close()

		return nil, errors.Join(fmt.Errorf("%w: %w", ErrStoreLocked, err), closeErr)
	}

	return file, nil
}

// closeStoreLock 释放文件锁并关闭锁文件句柄。
func closeStoreLock(file *os.File) error {
	unlockErr := unlockStoreFile(file)
	closeErr := file.Close()

	return errors.Join(unlockErr, closeErr)
}

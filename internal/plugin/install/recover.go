package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

// recoverLocked 先处理已验证事务日志，再加载完整 Catalog。
func (s *Store) recoverLocked(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.recoverJournals(ctx); err != nil {
		return err
	}
	if err := s.recoverUninstallCleanupIntents(ctx); err != nil {
		return err
	}
	// 卸载提交后留在 staging 的目录不参与 Catalog；清理失败必须让 Store 保持
	// 待恢复，不能把“已移出列表但残留未删”说成完全成功。
	if err := s.recoverUninstallStaging(ctx); err != nil {
		return err
	}
	if err := s.loadCatalog(ctx); err != nil {
		return err
	}

	return nil
}

// recoverJournals 扫描插件目录中的事务日志并逐个恢复。
//
// 只有文件名是合法 `<transaction>.json` 的普通文件才会被解析；其他未知文件
// 保持原样。损坏或矛盾的证据返回错误并保留，绝不做模式删除。
func (s *Store) recoverJournals(ctx context.Context) error {
	entries, err := readDirLimited(s.root, ".", maxMetadataEntries)
	if err != nil {
		return fmt.Errorf("%w: scan install root: %w", ErrRecovery, err)
	}

	count := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}

		name := entry.Name()
		if name == storeLockFilename || name == stagingDirname || name == uninstallCleanupDirname {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %q is a symlink", ErrRecovery, name)
		}
		if !entry.IsDir() {
			continue
		}
		if err := validateSingleSegment(name); err != nil {
			return fmt.Errorf("%w: plugin directory %q: %w", ErrRecovery, name, err)
		}

		transactionsLogical := name + "/" + transactionsDirname
		transactionsLocal, err := localizeLogical(transactionsLogical)
		if err != nil {
			return fmt.Errorf("%w: plugin directory %q: %w", ErrRecovery, name, err)
		}
		info, err := s.root.Lstat(transactionsLocal)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("%w: stat %q: %w", ErrRecovery, transactionsLogical, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%w: %q is not a real directory", ErrRecovery, transactionsLogical)
		}

		txEntries, err := readDirLimited(s.root, transactionsLogical, maxJournals)
		if err != nil {
			return fmt.Errorf("%w: scan %q: %w", ErrRecovery, transactionsLogical, err)
		}
		for _, txEntry := range txEntries {
			if err := ctx.Err(); err != nil {
				return err
			}

			tx, ok := strings.CutSuffix(txEntry.Name(), ".json")
			if !ok || !isTransactionID(tx) {
				// 未知文件不是有效事务记录，不自动删除也不作为指令。
				continue
			}
			if txEntry.Type()&os.ModeSymlink != 0 || !txEntry.Type().IsRegular() {
				return fmt.Errorf("%w: journal %q is not a regular file", ErrRecovery, txEntry.Name())
			}

			count++
			if count > maxJournals {
				return fmt.Errorf("%w: more than %d transaction journals", ErrMetadataLimit, maxJournals)
			}

			journalLogical := transactionsLogical + "/" + txEntry.Name()
			data, err := readMetadataFile(s.root, journalLogical)
			if err != nil {
				return fmt.Errorf("%w: read journal %q: %w", ErrRecovery, journalLogical, err)
			}
			journal, err := parseJournal(data, name, tx)
			if err != nil {
				return fmt.Errorf("%w: journal %q: %w", ErrRecovery, journalLogical, err)
			}
			if err := s.recoverJournal(ctx, name, tx, journal); err != nil {
				return err
			}
		}
	}

	return nil
}

// recoverJournal 按 current 的权威事实处理单个已验证事务。
//
// current 指向本事务目标：验证版本目录与实际清单后保留版本并清理日志。
// current 仍是旧引用（首次安装则缺失）：回滚本事务的新版本与暂存。
// 其他情况一律返回错误，保留证据而不猜测。
func (s *Store) recoverJournal(ctx context.Context, id, tx string, journal transactionJournal) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	current, hasCurrent, err := s.readCurrent(id)
	if err != nil {
		return fmt.Errorf("%w: plugin %q: %w", ErrRecovery, id, err)
	}

	switch {
	case hasCurrent && current.TransactionID == tx:
		// transaction ID 相同还不足以证明 current 是该事务的目标；清单、版本
		// 目录、来源和启用状态也必须完全一致，否则保留全部证据等待人工恢复。
		if !reflect.DeepEqual(current, journal.Record) {
			return fmt.Errorf("%w: plugin %q journal %q target does not match current", ErrRecovery, id, tx)
		}
		if err := s.verifyInstalledVersion(journal.Record); err != nil {
			return fmt.Errorf("%w: plugin %q journal %q: %w", ErrRecovery, id, tx, err)
		}
		if err := s.recoverDataMigration(ctx, journal.DataMigration, pluginstorage.MigrationComplete); err != nil {
			return fmt.Errorf("%w: plugin %q journal %q data completion: %w", ErrRecovery, id, tx, err)
		}
		if err := s.removeStaging(journal.Staging); err != nil {
			return fmt.Errorf("%w: plugin %q journal %q: %w", ErrRecovery, id, tx, err)
		}
		if err := s.removeTempFile(id, tx); err != nil {
			return fmt.Errorf("%w: plugin %q journal %q: %w", ErrRecovery, id, tx, err)
		}
		if err := s.removeJournalFile(id, tx); err != nil {
			return fmt.Errorf("%w: plugin %q journal %q: %w", ErrRecovery, id, tx, err)
		}

		return nil

	case !hasCurrent && journal.PreviousTransactionID == "":
		// 首次安装尚未发布 current，回滚本事务的新版本与暂存。
		return s.rollbackJournal(ctx, id, tx, journal)

	case hasCurrent && journal.PreviousRecord != nil && reflect.DeepEqual(current, *journal.PreviousRecord):
		// 更新尚未发布 current，回滚本事务的新版本，保留旧引用与旧版本。
		return s.rollbackJournal(ctx, id, tx, journal)

	default:
		got := ""
		if hasCurrent {
			got = current.TransactionID
		}

		return fmt.Errorf("%w: plugin %q journal %q: current transaction %q matches neither target nor previous",
			ErrRecovery, id, tx, got)
	}
}

// rollbackJournal 删除已验证事务的新版本、暂存与临时文件，最后删除日志。
func (s *Store) rollbackJournal(ctx context.Context, id, tx string, journal transactionJournal) error {
	if err := s.recoverDataMigration(ctx, journal.DataMigration, pluginstorage.MigrationRollback); err != nil {
		return fmt.Errorf("%w: plugin %q journal %q data rollback: %w", ErrRecovery, id, tx, err)
	}
	var cleanupErrs []error
	if err := s.removeTempFile(id, tx); err != nil {
		cleanupErrs = append(cleanupErrs, err)
	}
	if err := s.removeVersionDir(journal.Record); err != nil {
		cleanupErrs = append(cleanupErrs, err)
	}
	if err := s.removeStaging(journal.Staging); err != nil {
		cleanupErrs = append(cleanupErrs, err)
	}
	if len(cleanupErrs) == 0 {
		if err := s.removeJournalFile(id, tx); err != nil {
			cleanupErrs = append(cleanupErrs, err)
		}
	}
	if len(cleanupErrs) > 0 {
		return fmt.Errorf("%w: plugin %q journal %q: %w", ErrRecovery, id, tx, errors.Join(cleanupErrs...))
	}

	return nil
}

// recoverDataMigration 按 current 判定传入的数据恢复方向；无迁移事务无需操作。
func (s *Store) recoverDataMigration(ctx context.Context, migration *dataMigrationJournal,
	action pluginstorage.MigrationRecoveryAction,
) error {
	if migration == nil {
		return nil
	}
	return s.storage.RecoverMigration(ctx, pluginstorage.MigrationDescriptor{
		PluginID:           migration.PluginID,
		TemporaryDirectory: migration.TemporaryDirectory,
		BackupDirectory:    migration.BackupDirectory,
		HasSource:          migration.HasSource,
	}, action)
}

// loadCatalog 从 current.json 构建完整内存快照并校验版本树。
func (s *Store) loadCatalog(ctx context.Context) error {
	entries, err := readDirLimited(s.root, ".", maxMetadataEntries)
	if err != nil {
		return fmt.Errorf("%w: scan install root: %w", ErrRecovery, err)
	}

	records := make([]catalog.Record, 0, len(entries))
	var missing *MissingResourceError
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if name == storeLockFilename || name == stagingDirname || name == uninstallCleanupDirname {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %q is a symlink", ErrRecovery, name)
		}
		if !entry.IsDir() {
			// 未知普通文件不自动删除，也不参与 Catalog。
			continue
		}
		if err := validateSingleSegment(name); err != nil {
			return fmt.Errorf("%w: plugin directory %q: %w", ErrRecovery, name, err)
		}

		record, ok, err := s.readCurrent(name)
		if err != nil {
			return fmt.Errorf("%w: plugin %q: %w", ErrRecovery, name, err)
		}
		if !ok {
			hasState, err := s.pluginDirHasState(name)
			if err != nil {
				return fmt.Errorf("%w: plugin %q: %w", ErrRecovery, name, err)
			}
			if hasState {
				return fmt.Errorf("%w: plugin %q has versions or journals but no current.json", ErrRecovery, name)
			}

			continue
		}

		if err := s.verifyInstalledVersion(record); err != nil {
			if !s.missingInstalledResource(ctx, record, err) {
				return fmt.Errorf("%w: plugin %q: %w", ErrRecovery, name, err)
			}
			// 继续核对其余记录，任何元数据冲突都优先于资源缺失提示。
			if missing == nil || name < missing.record.Manifest.ID {
				missing = &MissingResourceError{root: s.rootPath, record: record.Clone(), cause: err}
			}
			continue
		}
		records = append(records, record)
		if len(records) > maxMetadataEntries {
			return fmt.Errorf("%w: more than %d plugin records", ErrMetadataLimit, maxMetadataEntries)
		}
	}

	if missing != nil {
		return missing
	}
	if err := s.catalog.Replace(records); err != nil {
		return fmt.Errorf("%w: load catalog: %w", ErrRecovery, err)
	}

	return nil
}

// readCurrent 有界读取并严格解析插件的 current.json。
func (s *Store) readCurrent(id string) (catalog.Record, bool, error) {
	logical := id + "/" + currentFilename
	data, err := readMetadataFile(s.root, logical)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return catalog.Record{}, false, nil
		}

		return catalog.Record{}, false, err
	}

	record, err := catalog.Parse(data)
	if err != nil {
		return catalog.Record{}, false, err
	}
	if record.Manifest.ID != id {
		return catalog.Record{}, false, fmt.Errorf("%w: current plugin id %q does not match directory %q",
			ErrInvalidMetadata, record.Manifest.ID, id)
	}

	return record, true, nil
}

// pluginDirHasState 判断没有 current 的插件目录是否仍含版本或有效事务日志。
func (s *Store) pluginDirHasState(id string) (bool, error) {
	versionsLogical := id + "/" + versionsDirname
	versionsLocal, err := localizeLogical(versionsLogical)
	if err != nil {
		return false, err
	}
	versionsInfo, err := s.root.Lstat(versionsLocal)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err == nil {
		if versionsInfo.Mode()&os.ModeSymlink != 0 || !versionsInfo.IsDir() {
			return false, fmt.Errorf("%w: %q is not a real directory", ErrUnsafeMetadata, versionsLogical)
		}
		versions, err := readDirLimited(s.root, versionsLogical, maxMetadataEntries)
		if err != nil {
			return false, err
		}
		if len(versions) > 0 {
			return true, nil
		}
	}

	transactionsLogical := id + "/" + transactionsDirname
	transactionsLocal, err := localizeLogical(transactionsLogical)
	if err != nil {
		return false, err
	}
	txInfo, err := s.root.Lstat(transactionsLocal)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err == nil {
		if txInfo.Mode()&os.ModeSymlink != 0 || !txInfo.IsDir() {
			return false, fmt.Errorf("%w: %q is not a real directory", ErrUnsafeMetadata, transactionsLogical)
		}
		transactions, err := readDirLimited(s.root, transactionsLogical, maxJournals)
		if err != nil {
			return false, err
		}
		for _, entry := range transactions {
			tx, ok := strings.CutSuffix(entry.Name(), ".json")
			if ok && isTransactionID(tx) {
				return true, nil
			}
		}
	}

	return false, nil
}

// verifyInstalledVersion 确认 current 指向的真实版本目录与记录一致。
func (s *Store) verifyInstalledVersion(record catalog.Record) error {
	expected, err := catalog.VersionDirectory(record.Manifest.ID, record.Manifest.Version, record.TransactionID)
	if err != nil {
		return err
	}
	if record.Directory != expected {
		return fmt.Errorf("%w: directory %q, want %q", ErrInvalidMetadata, record.Directory, expected)
	}

	local, err := localizeLogical(record.Directory)
	if err != nil {
		return err
	}
	info, err := s.root.Lstat(local)
	if err != nil {
		return fmt.Errorf("version directory %q: %w", record.Directory, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%w: version directory %q is not a real directory", ErrUnsafeMetadata, record.Directory)
	}

	versionRoot, err := s.root.OpenRoot(local)
	if err != nil {
		return fmt.Errorf("open version directory %q: %w", record.Directory, err)
	}
	defer func() { _ = versionRoot.Close() }()

	data, err := readMetadataFile(versionRoot, manifest.Filename)
	if err != nil {
		return fmt.Errorf("version %q manifest: %w", record.Directory, err)
	}
	parsed, err := manifest.Parse(data)
	if err != nil {
		return fmt.Errorf("version %q manifest: %w", record.Directory, err)
	}
	if !reflect.DeepEqual(parsed, record.Manifest) {
		return fmt.Errorf("%w: version %q manifest does not match record", ErrManifestMismatch, record.Directory)
	}
	if err := verifyResourceNoSymlink(versionRoot, parsed.Entry, true, ErrMissingEntry, ErrInvalidEntry); err != nil {
		return err
	}
	if parsed.Icon != "" {
		if err := verifyResourceNoSymlink(versionRoot, parsed.Icon, false, ErrMissingIcon, ErrMissingIcon); err != nil {
			return err
		}
	}

	return nil
}

// removeVersionDir 删除已验证记录绑定的版本目录。
func (s *Store) removeVersionDir(record catalog.Record) error {
	expected, err := catalog.VersionDirectory(record.Manifest.ID, record.Manifest.Version, record.TransactionID)
	if err != nil {
		return err
	}
	if record.Directory != expected {
		return fmt.Errorf("%w: version directory %q is not bound to record", ErrInvalidMetadata, record.Directory)
	}

	return s.ops.removeAll(s.root, record.Directory)
}

// removeStaging 删除已验证逻辑暂存路径。
func (s *Store) removeStaging(logical string) error {
	if logical == "" {
		return nil
	}
	if err := validateStagingLogical(logical); err != nil {
		return err
	}

	return s.ops.removeAll(s.root, logical)
}

// removeTempFile 删除本事务绑定的 current 临时文件；不存在视为成功。
func (s *Store) removeTempFile(id, tx string) error {
	if !isTransactionID(tx) {
		return fmt.Errorf("%w: transaction id %q", ErrInvalidMetadata, tx)
	}

	return s.ops.remove(s.root, id+"/"+currentFilename+"."+tx+".tmp")
}

// removeJournalFile 删除本事务绑定的日志文件；不存在视为成功。
func (s *Store) removeJournalFile(id, tx string) error {
	if !isTransactionID(tx) {
		return fmt.Errorf("%w: transaction id %q", ErrInvalidMetadata, tx)
	}

	return s.ops.remove(s.root, id+"/"+transactionsDirname+"/"+tx+".json")
}

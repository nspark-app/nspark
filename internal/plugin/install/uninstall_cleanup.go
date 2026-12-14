package install

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	uninstallCleanupDirname = "uninstall-cleanup"
	uninstallCleanupVersion = 1
)

// UninstallCleanup 是一个已提交卸载尚未完成的数据清理步骤。
type UninstallCleanup struct {
	PluginID             string
	TransactionID        string
	DeleteData           bool
	DataPending          bool
	TempPending          bool
	LegacyStoragePending bool
	GrantPending         bool
}

type uninstallCleanupJournal struct {
	Record      catalog.Record
	DeleteData  bool
	HostCleanup bool
}

type uninstallCleanupWire struct {
	FormatVersion uint32         `json:"formatVersion"`
	Record        jsontext.Value `json:"record"`
	DeleteData    bool           `json:"deleteData"`
	HostCleanup   bool           `json:"hostCleanup,omitzero"`
}

var resolveUninstallCleanupSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return (&jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"formatVersion": {Type: "integer", Minimum: jsonschema.Ptr(float64(uninstallCleanupVersion)), Maximum: jsonschema.Ptr(float64(uninstallCleanupVersion))},
			"record":        {Type: "object"},
			"deleteData":    {Type: "boolean"},
			"hostCleanup":   {Type: "boolean"},
		},
		Required:             []string{"formatVersion", "record", "deleteData"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}).Resolve(nil)
})

// UninstallWithData 提交卸载并持久化后续清理意图。
//
// 持久数据只在 deleteData 为 true 时标记待清理；临时数据始终标记待清理。
// 实际删除由安装流程在提交之后执行，并逐项持久化完成状态，应用重启后可续做。
func (s *Store) UninstallWithData(ctx context.Context, expected catalog.Record, deleteData bool) (UninstallResult, error) {
	return s.uninstall(ctx, expected, &uninstallCleanupJournal{DeleteData: deleteData})
}

// UninstallWithHostCleanup 在数据清理意图之外登记宿主侧清理步骤。
//
// 宿主侧步骤由应用层注入的回调执行，安装层只负责把意图和完成标记持久化，
// 旧分区与持久数据共用删除选择，授权记录在每次卸载后重置。
func (s *Store) UninstallWithHostCleanup(ctx context.Context, expected catalog.Record, deleteData bool) (UninstallResult, error) {
	return s.uninstall(ctx, expected, &uninstallCleanupJournal{
		DeleteData:  deleteData,
		HostCleanup: true,
	})
}

// PendingUninstallCleanups 返回已提交且仍待处理的卸载数据清理步骤。
//
// 尚未提交的意图会在 current 仍指向原事务时安全丢弃；同 ID 已有新事务时只
// 丢弃旧意图，不触碰新事务共用的数据目录。
func (s *Store) PendingUninstallCleanups(ctx context.Context) ([]UninstallCleanup, error) {
	if s == nil || s.opsLock == nil || s.catalog == nil {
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

	return s.pendingUninstallCleanupsLocked(ctx)
}

// CompleteUninstallTempCleanup 持久化某插件临时目录清理已成功。
func (s *Store) CompleteUninstallTempCleanup(ctx context.Context, id, transactionID string) error {
	return s.completeUninstallCleanup(ctx, id, transactionID, "temp")
}

// CompleteUninstallDataCleanup 持久化某插件持久数据清理已成功。
func (s *Store) CompleteUninstallDataCleanup(ctx context.Context, id, transactionID string) error {
	return s.completeUninstallCleanup(ctx, id, transactionID, "data")
}

// CompleteUninstallLegacyStorageCleanup 持久化宿主旧存储分区清理已成功。
func (s *Store) CompleteUninstallLegacyStorageCleanup(ctx context.Context, id, transactionID string) error {
	return s.completeUninstallCleanup(ctx, id, transactionID, "legacy-storage")
}

// CompleteUninstallGrantCleanup 持久化插件授权记录清理已成功。
func (s *Store) CompleteUninstallGrantCleanup(ctx context.Context, id, transactionID string) error {
	return s.completeUninstallCleanup(ctx, id, transactionID, "grants")
}

func (s *Store) completeUninstallCleanup(ctx context.Context, id, transactionID, step string) error {
	if s == nil || s.opsLock == nil || s.catalog == nil {
		return ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if !manifest.ValidID(id) || !isTransactionID(transactionID) ||
		(step != "temp" && step != "data" && step != "legacy-storage" && step != "grants") {
		return fmt.Errorf("%w: uninstall cleanup identity or step is invalid", ErrInvalidMetadata)
	}
	release, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := s.checkWritable(); err != nil {
		return err
	}

	journal, exists, err := s.readUninstallCleanup(transactionID)
	if err != nil || !exists {
		return err
	}
	if journal.Record.Manifest.ID != id {
		return fmt.Errorf("%w: cleanup plugin id does not match journal", ErrRecovery)
	}
	committed, err := s.uninstallCleanupCommitted(transactionID)
	if err != nil {
		return err
	}
	if !committed {
		return fmt.Errorf("%w: uninstall cleanup has not committed", ErrRecovery)
	}
	if !journal.requires(step) {
		return fmt.Errorf("%w: cleanup step %q was not requested", ErrRecovery, step)
	}
	current, hasCurrent, err := s.readCurrent(id)
	if err != nil {
		return fmt.Errorf("%w: inspect uninstall cleanup current: %w", ErrRecovery, err)
	}
	if hasCurrent {
		if current.TransactionID == transactionID && !reflect.DeepEqual(current, journal.Record) {
			return fmt.Errorf("%w: uninstall cleanup record differs from current", ErrRecovery)
		}
		if current.TransactionID != transactionID {
			return s.discardUninstallCleanup(transactionID)
		}
		return fmt.Errorf("%w: uninstall cleanup is not committed", ErrTransactionConflict)
	}

	marker := uninstallCleanupMarkerPath(transactionID, step)
	created, createErr := s.ops.createFile(s.root, marker, nil)
	if createErr != nil && !errors.Is(createErr, fs.ErrExist) {
		if created {
			if done, markerErr := s.uninstallCleanupMarkerDone(transactionID, step); done && markerErr == nil {
				return errors.Join(createErr, s.finalizeUninstallCleanupIfComplete(transactionID, journal))
			} else if markerErr != nil {
				return errors.Join(createErr, markerErr)
			}
		}
		return fmt.Errorf("install: record uninstall cleanup completion: %w", createErr)
	}
	done, err := s.uninstallCleanupMarkerDone(transactionID, step)
	if err != nil {
		return err
	}
	if !done {
		return fmt.Errorf("%w: uninstall cleanup marker is missing after creation", ErrRecovery)
	}

	return s.finalizeUninstallCleanupIfComplete(transactionID, journal)
}

func (s *Store) pendingUninstallCleanupsLocked(ctx context.Context) ([]UninstallCleanup, error) {
	if err := s.ensureUninstallCleanupDir(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	entries, err := readDirLimited(s.root, uninstallCleanupDirname, maxMetadataEntries)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: scan uninstall cleanup records: %w", ErrRecovery, err)
	}

	cleanups := make([]UninstallCleanup, 0, len(entries))
	journalCount := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		transactionID, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !isTransactionID(transactionID) {
			continue
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return nil, fmt.Errorf("%w: uninstall cleanup record %q is not a regular file", ErrRecovery, entry.Name())
		}
		journalCount++
		if journalCount > maxJournals {
			return nil, fmt.Errorf("%w: more than %d uninstall cleanup records", ErrMetadataLimit, maxJournals)
		}
		journal, exists, err := s.readUninstallCleanup(transactionID)
		if err != nil {
			return nil, err
		}
		if !exists {
			continue
		}
		id := journal.Record.Manifest.ID
		_, hasCurrent, err := s.readCurrent(id)
		if err != nil {
			return nil, fmt.Errorf("%w: inspect plugin %q for uninstall cleanup: %w", ErrRecovery, id, err)
		}
		if hasCurrent {
			if err := s.discardUninstallCleanup(transactionID); err != nil {
				return nil, err
			}
			continue
		}
		if hasState, err := s.pluginDirHasState(id); err != nil {
			return nil, fmt.Errorf("%w: inspect uninstalled plugin %q: %w", ErrRecovery, id, err)
		} else if hasState {
			return nil, fmt.Errorf("%w: plugin %q has state without current during uninstall cleanup", ErrRecovery, id)
		}

		committed, err := s.uninstallCleanupCommitted(transactionID)
		if err != nil {
			return nil, err
		}
		if !committed {
			return nil, fmt.Errorf("%w: uninstall cleanup %q lacks a commit marker", ErrRecovery, transactionID)
		}
		cleanup, err := s.uninstallCleanupState(journal)
		if err != nil {
			return nil, err
		}
		if cleanup.pending() {
			cleanups = append(cleanups, cleanup)
			continue
		}
		if err := s.discardUninstallCleanup(transactionID); err != nil {
			return nil, err
		}
	}
	slices.SortFunc(cleanups, func(left, right UninstallCleanup) int {
		return strings.Compare(left.TransactionID, right.TransactionID)
	})

	return cleanups, nil
}

func (s *Store) writeUninstallCleanup(journal uninstallCleanupJournal) error {
	if err := s.ensureUninstallCleanupDir(); err != nil {
		return err
	}
	data, err := encodeUninstallCleanup(journal)
	if err != nil {
		return err
	}
	logical := uninstallCleanupJournalPath(journal.Record.TransactionID)
	created, writeErr := s.ops.createFile(s.root, logical, data)
	if writeErr != nil {
		if created {
			removeErr := s.ops.remove(s.root, logical)
			if removeErr != nil {
				s.markNeedsRecovery()
			}
			return errors.Join(fmt.Errorf("install: write uninstall cleanup record: %w", writeErr), removeErr)
		}
		return fmt.Errorf("install: write uninstall cleanup record: %w", writeErr)
	}

	return nil
}

func (s *Store) readUninstallCleanup(transactionID string) (uninstallCleanupJournal, bool, error) {
	if !isTransactionID(transactionID) {
		return uninstallCleanupJournal{}, false, fmt.Errorf("%w: invalid uninstall transaction id", ErrRecovery)
	}
	data, err := readMetadataFile(s.root, uninstallCleanupJournalPath(transactionID))
	if errors.Is(err, fs.ErrNotExist) {
		return uninstallCleanupJournal{}, false, nil
	}
	if err != nil {
		return uninstallCleanupJournal{}, false, fmt.Errorf("%w: read uninstall cleanup record %q: %w", ErrRecovery, transactionID, err)
	}
	journal, err := parseUninstallCleanup(data, transactionID)
	if err != nil {
		return uninstallCleanupJournal{}, false, fmt.Errorf("%w: uninstall cleanup record %q: %w", ErrRecovery, transactionID, err)
	}

	return journal, true, nil
}

func (s *Store) markUninstallCommitted(record catalog.Record) error {
	transactionID := record.TransactionID
	journal, exists, err := s.readUninstallCleanup(transactionID)
	if err != nil {
		return err
	}
	if !exists || !reflect.DeepEqual(journal.Record, record) {
		return fmt.Errorf("%w: uninstall cleanup intent does not match committed record", ErrRecovery)
	}
	stagingLogical := stagingDirname + "/" + uninstallStagingPrefix + transactionID
	if err := validateUninstallStagingLogical(stagingLogical); err != nil {
		return err
	}
	info, err := s.root.Lstat(stagingLogical)
	if err != nil {
		return fmt.Errorf("%w: inspect committed uninstall staging: %w", ErrRecovery, err)
	}
	if iconPathUnsafe(info) || !info.IsDir() {
		return fmt.Errorf("%w: committed uninstall staging is not a real directory", ErrUnsafeMetadata)
	}
	data, err := readMetadataFile(s.root, stagingLogical+"/"+currentFilename)
	if err != nil {
		return fmt.Errorf("%w: read committed uninstall record: %w", ErrRecovery, err)
	}
	stagedRecord, err := catalog.Parse(data)
	if err != nil || !reflect.DeepEqual(stagedRecord, record) {
		return fmt.Errorf("%w: uninstall staging does not match cleanup record", ErrRecovery)
	}
	_, hasCurrent, err := s.readCurrent(record.Manifest.ID)
	if err != nil {
		return fmt.Errorf("%w: inspect current after uninstall rename: %w", ErrRecovery, err)
	}
	if hasCurrent {
		return fmt.Errorf("%w: current still exists after uninstall rename", ErrRecovery)
	}

	return s.createUninstallCleanupMarker(transactionID, "committed")
}

func (s *Store) createUninstallCleanupMarker(transactionID, step string) error {
	marker := uninstallCleanupMarkerPath(transactionID, step)
	created, err := s.ops.createFile(s.root, marker, nil)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		if created {
			if done, markerErr := s.uninstallCleanupMarkerDone(transactionID, step); done && markerErr == nil {
				return nil
			} else if markerErr != nil {
				return errors.Join(fmt.Errorf("install: record uninstall cleanup marker: %w", err), markerErr)
			}
		}
		return fmt.Errorf("install: record uninstall cleanup marker: %w", err)
	}
	done, err := s.uninstallCleanupMarkerDone(transactionID, step)
	if err != nil {
		return err
	}
	if !done {
		return fmt.Errorf("%w: uninstall cleanup marker is missing after creation", ErrRecovery)
	}

	return nil
}

func (s *Store) uninstallCleanupCommitted(transactionID string) (bool, error) {
	return s.uninstallCleanupMarkerDone(transactionID, "committed")
}

func (s *Store) discardUninstallCleanupsForPlugin(ctx context.Context, id string) error {
	if err := s.ensureUninstallCleanupDir(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	entries, err := readDirLimited(s.root, uninstallCleanupDirname, maxMetadataEntries)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: scan stale uninstall cleanup records: %w", ErrRecovery, err)
	}
	journalCount := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		transactionID, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !isTransactionID(transactionID) {
			continue
		}
		journalCount++
		if journalCount > maxJournals {
			return fmt.Errorf("%w: more than %d uninstall cleanup records", ErrMetadataLimit, maxJournals)
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return fmt.Errorf("%w: uninstall cleanup record %q is not a regular file", ErrRecovery, entry.Name())
		}
		journal, exists, err := s.readUninstallCleanup(transactionID)
		if err != nil {
			return err
		}
		if exists && journal.Record.Manifest.ID == id {
			if err := s.discardUninstallCleanup(transactionID); err != nil {
				return err
			}
		}
	}

	return nil
}

func (s *Store) recoverUninstallCleanupIntents(ctx context.Context) error {
	if err := s.ensureUninstallCleanupDir(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("%w: %w", ErrRecovery, err)
	}
	entries, err := readDirLimited(s.root, uninstallCleanupDirname, maxMetadataEntries)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: scan uninstall cleanup records: %w", ErrRecovery, err)
	}
	journalCount := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		transactionID, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !isTransactionID(transactionID) {
			continue
		}
		journalCount++
		if journalCount > maxJournals {
			return fmt.Errorf("%w: more than %d uninstall cleanup records", ErrMetadataLimit, maxJournals)
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return fmt.Errorf("%w: uninstall cleanup record %q is not a regular file", ErrRecovery, entry.Name())
		}
		journal, exists, err := s.readUninstallCleanup(transactionID)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		id := journal.Record.Manifest.ID
		current, hasCurrent, err := s.readCurrent(id)
		if err != nil {
			return fmt.Errorf("%w: inspect plugin %q during uninstall recovery: %w", ErrRecovery, id, err)
		}
		stagingLogical := stagingDirname + "/" + uninstallStagingPrefix + transactionID
		stagingExists, err := s.pathExists(stagingLogical)
		if err != nil {
			return fmt.Errorf("%w: inspect uninstall staging: %w", ErrRecovery, err)
		}
		committed, err := s.uninstallCleanupCommitted(transactionID)
		if err != nil {
			return err
		}
		if hasCurrent {
			if current.TransactionID == transactionID && !reflect.DeepEqual(current, journal.Record) {
				return fmt.Errorf("%w: uninstall cleanup record differs from current", ErrRecovery)
			}
			if current.TransactionID == transactionID && stagingExists {
				return fmt.Errorf("%w: current and uninstall staging both exist for transaction %q", ErrRecovery, transactionID)
			}
			if !committed || current.TransactionID != transactionID {
				if err := s.discardUninstallCleanup(transactionID); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("%w: committed uninstall still has current record", ErrRecovery)
		}
		if !committed {
			if !stagingExists {
				return fmt.Errorf("%w: uninstall cleanup %q has no commit evidence", ErrRecovery, transactionID)
			}
			if err := s.markUninstallCommitted(journal.Record); err != nil {
				return err
			}
		}
	}

	return nil
}

func (s *Store) discardUninstallCleanup(transactionID string) error {
	if err := s.removeUninstallCleanupRecord(transactionID); err != nil {
		return err
	}
	for _, step := range []string{"temp", "data", "legacy-storage", "grants", "committed"} {
		if err := s.removeUninstallCleanupMarker(transactionID, step); err != nil {
			return err
		}
	}

	return nil
}

// 旧日志没有 hostCleanup，恢复时不能为它追加宿主清理操作。
func (journal uninstallCleanupJournal) requires(step string) bool {
	switch step {
	case "temp":
		return true
	case "data":
		return journal.DeleteData
	case "legacy-storage":
		return journal.HostCleanup && journal.DeleteData
	case "grants":
		return journal.HostCleanup
	default:
		return false
	}
}

func (cleanup UninstallCleanup) pending() bool {
	return cleanup.TempPending || cleanup.DataPending || cleanup.LegacyStoragePending || cleanup.GrantPending
}

func (s *Store) uninstallCleanupState(journal uninstallCleanupJournal) (UninstallCleanup, error) {
	cleanup := UninstallCleanup{
		PluginID: journal.Record.Manifest.ID, TransactionID: journal.Record.TransactionID,
		DeleteData: journal.DeleteData,
	}
	for _, step := range []struct {
		name    string
		pending *bool
	}{
		{"temp", &cleanup.TempPending}, {"data", &cleanup.DataPending},
		{"legacy-storage", &cleanup.LegacyStoragePending}, {"grants", &cleanup.GrantPending},
	} {
		if !journal.requires(step.name) {
			continue
		}
		done, err := s.uninstallCleanupMarkerDone(cleanup.TransactionID, step.name)
		if err != nil {
			return UninstallCleanup{}, err
		}
		*step.pending = !done
	}
	return cleanup, nil
}

func (s *Store) finalizeUninstallCleanupIfComplete(transactionID string, journal uninstallCleanupJournal) error {
	cleanup, err := s.uninstallCleanupState(journal)
	if err != nil || cleanup.pending() {
		return err
	}
	return s.discardUninstallCleanup(transactionID)
}

func (s *Store) removeUninstallCleanupRecord(transactionID string) error {
	if !isTransactionID(transactionID) {
		return fmt.Errorf("%w: invalid uninstall transaction id", ErrInvalidMetadata)
	}
	if err := s.ops.remove(s.root, uninstallCleanupJournalPath(transactionID)); err != nil {
		return fmt.Errorf("%w: remove uninstall cleanup record: %w", ErrCleanup, err)
	}

	return nil
}

func (s *Store) removeUninstallCleanupMarker(transactionID, step string) error {
	done, err := s.uninstallCleanupMarkerDone(transactionID, step)
	if err != nil || !done {
		return err
	}
	if err := s.ops.remove(s.root, uninstallCleanupMarkerPath(transactionID, step)); err != nil {
		return fmt.Errorf("%w: remove uninstall cleanup marker: %w", ErrCleanup, err)
	}

	return nil
}

func (s *Store) uninstallCleanupMarkerDone(transactionID, step string) (bool, error) {
	if !isTransactionID(transactionID) ||
		(step != "temp" && step != "data" && step != "legacy-storage" && step != "grants" && step != "committed") {
		return false, fmt.Errorf("%w: invalid uninstall cleanup marker", ErrInvalidMetadata)
	}
	logical := uninstallCleanupMarkerPath(transactionID, step)
	local, err := localizeLogical(logical)
	if err != nil {
		return false, err
	}
	info, err := s.root.Lstat(local)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: inspect uninstall cleanup marker: %w", ErrRecovery, err)
	}
	if iconPathUnsafe(info) || !info.Mode().IsRegular() || info.Size() != 0 {
		return false, fmt.Errorf("%w: uninstall cleanup marker %q is not an empty regular file", ErrRecovery, logical)
	}

	return true, nil
}

func (s *Store) ensureUninstallCleanupDir() error {
	if err := s.root.Mkdir(uninstallCleanupDirname, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		if errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return fmt.Errorf("install: create uninstall cleanup directory: %w", err)
	}
	info, err := s.root.Lstat(uninstallCleanupDirname)
	if err != nil {
		return err
	}
	if iconPathUnsafe(info) || !info.IsDir() {
		return fmt.Errorf("%w: uninstall cleanup path is not a real directory", ErrUnsafeMetadata)
	}

	return nil
}

func uninstallCleanupJournalPath(transactionID string) string {
	return uninstallCleanupDirname + "/" + transactionID + ".json"
}

func uninstallCleanupMarkerPath(transactionID, step string) string {
	return uninstallCleanupDirname + "/" + transactionID + "." + step + ".done"
}

func encodeUninstallCleanup(journal uninstallCleanupJournal) ([]byte, error) {
	if journal.Record.Manifest.ID == "" || !isTransactionID(journal.Record.TransactionID) {
		return nil, fmt.Errorf("%w: invalid uninstall cleanup record identity", ErrInvalidJournal)
	}
	record, err := catalog.Encode(journal.Record)
	if err != nil {
		return nil, fmt.Errorf("%w: uninstall cleanup record: %w", ErrInvalidJournal, err)
	}
	data, err := json.Marshal(uninstallCleanupWire{
		FormatVersion: uninstallCleanupVersion,
		Record:        jsontext.Value(record),
		DeleteData:    journal.DeleteData,
		HostCleanup:   journal.HostCleanup,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: encode uninstall cleanup record: %w", ErrInvalidJournal, err)
	}

	return data, nil
}

func parseUninstallCleanup(data []byte, transactionID string) (uninstallCleanupJournal, error) {
	if !isTransactionID(transactionID) {
		return uninstallCleanupJournal{}, fmt.Errorf("%w: invalid uninstall transaction id", ErrInvalidJournal)
	}
	var raw any
	if err := json.Unmarshal(data, &raw); err != nil {
		return uninstallCleanupJournal{}, fmt.Errorf("%w: %w", ErrInvalidJournal, err)
	}
	schema, err := resolveUninstallCleanupSchema()
	if err != nil {
		return uninstallCleanupJournal{}, fmt.Errorf("install: internal uninstall cleanup schema error: %w", err)
	}
	if err := schema.Validate(raw); err != nil {
		return uninstallCleanupJournal{}, fmt.Errorf("%w: %w", ErrInvalidJournal, err)
	}
	var wire uninstallCleanupWire
	if err := json.Unmarshal(data, &wire, json.RejectUnknownMembers(true)); err != nil {
		return uninstallCleanupJournal{}, fmt.Errorf("%w: %w", ErrInvalidJournal, err)
	}
	if wire.FormatVersion != uninstallCleanupVersion {
		return uninstallCleanupJournal{}, fmt.Errorf("%w: unsupported uninstall cleanup format version", ErrInvalidJournal)
	}
	record, err := catalog.Parse(wire.Record)
	if err != nil {
		return uninstallCleanupJournal{}, fmt.Errorf("%w: cleanup record: %w", ErrInvalidJournal, err)
	}
	if record.TransactionID != transactionID {
		return uninstallCleanupJournal{}, fmt.Errorf("%w: uninstall transaction does not match filename", ErrInvalidJournal)
	}
	expectedDirectory, err := catalog.VersionDirectory(record.Manifest.ID, record.Manifest.Version, transactionID)
	if err != nil || record.Directory != expectedDirectory {
		return uninstallCleanupJournal{}, fmt.Errorf("%w: uninstall record directory does not match identity", ErrInvalidJournal)
	}

	return uninstallCleanupJournal{
		Record:      record,
		DeleteData:  wire.DeleteData,
		HostCleanup: wire.HostCleanup,
	}, nil
}

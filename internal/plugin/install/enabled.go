package install

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const (
	enabledTempPrefix     = currentFilename + ".enabled-"
	enabledObserveTimeout = 2 * time.Second
)

// SetEnabled 只更新指定已安装插件的启用状态，不安装、删除或执行插件内容。
//
// expected 必须是调用方明确读取的完整 Catalog 记录；内存快照、磁盘 current
// 或版本身份发生任何变化都会返回冲突。启用时复核实际清单、宿主兼容性、入口
// 和图标的文件形态，禁用时允许版本内容损坏但仍检查安装根和目录身份。
// 同值请求复核后返回 Committed=false；已发布时即使收尾报错也返回 Committed=true。
// 状态临时文件不交给安装事务回滚；Recover 只重新复核 current/版本并保留未知证据。
func (s *Store) SetEnabled(ctx context.Context, expected catalog.Record, enabled bool,
	host manifest.Host) (CommitResult, error) {
	if s == nil || s.opsLock == nil || s.catalog == nil {
		return CommitResult{}, ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}

	release, err := s.acquire(ctx)
	if err != nil {
		return CommitResult{}, err
	}
	defer release()

	if err := s.checkWritable(); err != nil {
		return CommitResult{}, err
	}
	if s.root == nil {
		return CommitResult{}, ErrStoreClosed
	}
	if err := ctx.Err(); err != nil {
		return CommitResult{}, err
	}

	canonicalExpected, err := canonicalRecord(expected)
	if err != nil {
		return CommitResult{}, err
	}
	id := canonicalExpected.Manifest.ID
	currentSnapshot, ok := s.Lookup(id)
	if !ok {
		return CommitResult{}, ErrPluginNotInstalled
	}
	if !reflect.DeepEqual(currentSnapshot, canonicalExpected) {
		return CommitResult{}, fmt.Errorf("%w: in-memory record changed", ErrTransactionConflict)
	}
	if err := checkBundleRoot(ctx, s.rootPath); err != nil {
		return CommitResult{}, err
	}
	if _, err := s.requireCurrent(ctx, canonicalExpected); err != nil {
		return CommitResult{}, err
	}
	if err := s.verifyEnabledState(ctx, canonicalExpected, enabled, host); err != nil {
		return CommitResult{}, err
	}
	if _, err := s.requireCurrent(ctx, canonicalExpected); err != nil {
		return CommitResult{}, err
	}

	target := canonicalExpected.Clone()
	target.Enabled = enabled
	if enabled == canonicalExpected.Enabled {
		return CommitResult{Record: target.Clone()}, nil
	}
	targetData, err := catalog.Encode(target)
	if err != nil {
		return CommitResult{}, fmt.Errorf("install: encode enabled record: %w", err)
	}
	if len(targetData) > maxMetadataFileBytes {
		return CommitResult{}, ErrMetadataLimit
	}
	tempLogical, err := s.newEnabledTemp(id)
	if err != nil {
		return CommitResult{}, err
	}
	created, err := s.ops.createFile(s.root, tempLogical, targetData)
	if err != nil {
		cause := fmt.Errorf("write enabled temp: %w", err)
		if !created {
			return CommitResult{}, &CommitError{State: CommitNotCommitted, Err: cause}
		}

		return s.failEnabledBeforePublish(tempLogical, cause)
	}
	if err := ctx.Err(); err != nil {
		return s.failEnabledBeforePublish(tempLogical, err)
	}
	if _, err := s.requireCurrent(ctx, canonicalExpected); err != nil {
		return s.failEnabledBeforePublish(tempLogical, err)
	}
	if err := ctx.Err(); err != nil {
		return s.failEnabledBeforePublish(tempLogical, err)
	}

	currentLogical := id + "/" + currentFilename
	replaceErr := s.ops.replace(s.root, tempLogical, currentLogical)
	if replaceErr != nil {
		observed, hasCurrent, observeErr := s.observeCurrent(id)
		targetObserved := observeErr == nil && hasCurrent && reflect.DeepEqual(observed, target)
		previousObserved := observeErr == nil && hasCurrent && reflect.DeepEqual(observed, canonicalExpected)
		switch {
		case targetObserved:
			return s.finishEnabled(target, tempLogical, fmt.Errorf("publish enabled state: %w", replaceErr))
		case previousObserved:
			return s.failEnabledBeforePublish(tempLogical,
				fmt.Errorf("publish enabled state: %w", replaceErr))
		default:
			s.markNeedsRecovery()
			cause := fmt.Errorf("publish enabled state: %w", replaceErr)
			if observeErr != nil {
				cause = errors.Join(cause, fmt.Errorf("observe current: %w", observeErr))
			}

			return CommitResult{}, &CommitError{
				State:     CommitUncertain,
				Committed: false,
				Err:       errors.Join(ErrUncertainCommit, cause),
			}
		}
	}

	return s.finishEnabled(target, tempLogical, nil)
}

// canonicalRecord 验证 expected 并通过 JSON 往返取得独立规范记录。
func canonicalRecord(record catalog.Record) (catalog.Record, error) {
	data, err := catalog.Encode(record)
	if err != nil {
		return catalog.Record{}, err
	}
	canonical, err := catalog.Parse(data)
	if err != nil {
		return catalog.Record{}, err
	}

	return canonical, nil
}

// requireCurrent 确认磁盘 current 仍是调用方取得的完整记录。
func (s *Store) requireCurrent(ctx context.Context, expected catalog.Record) (catalog.Record, error) {
	current, ok, err := s.readCurrentContext(ctx, expected.Manifest.ID)
	if err != nil {
		return catalog.Record{}, fmt.Errorf("install: read current: %w", err)
	}
	if !ok || !reflect.DeepEqual(current, expected) {
		return catalog.Record{}, fmt.Errorf("%w: disk current changed", ErrTransactionConflict)
	}

	return current, nil
}

// verifyEnabledState 复核状态变更对应的安装内容。
func (s *Store) verifyEnabledState(ctx context.Context, record catalog.Record, enabled bool,
	host manifest.Host) error {
	if !enabled {
		// Record 已由 Catalog 校验并与 current 完整比较；禁用不打开版本内容。
		return checkBundleDirectories(ctx, s.root, record.Directory)
	}

	return s.inspectInstalledVersion(ctx, record, installedVersionPolicy{
		manifestBytes: maxMetadataFileBytes,
		host:          host,
	}, func(versionRoot *os.Root, record catalog.Record) error {
		return verifyEnabledEntry(versionRoot, record.Manifest.Entry)
	})
}

// verifyEnabledEntry 只检查入口的安全路径、普通句柄及非空大小上界，不读取正文。
func verifyEnabledEntry(root *os.Root, logical string) (retErr error) {
	file, info, err := openBundleFile(root, logical, ErrMissingEntry, ErrInvalidEntry)
	if err != nil {
		return err
	}
	defer func() {
		if err := file.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("install: close enabled file %q: %w", logical, err))
		}
	}()
	if info.Size() <= 0 {
		return fmt.Errorf("%w: %q is empty or has invalid size", ErrInvalidEntry, logical)
	}
	if info.Size() > maxBundleReadBytes {
		return fmt.Errorf("%w: %q exceeds %d bytes", ErrBundleTooLarge, logical, maxBundleReadBytes)
	}

	return nil
}

// readCurrentContext 在有界字节读取和取消检查下解析 current。
func (s *Store) readCurrentContext(ctx context.Context, id string) (catalog.Record, bool, error) {
	data, err := readVersionFile(ctx, s.root, id+"/"+currentFilename, maxMetadataFileBytes,
		fs.ErrNotExist, ErrInvalidMetadata, ErrMetadataLimit, false)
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

// observeCurrent 在替换报错后使用独立的短时限读取，避免原调用取消导致无法判定提交点。
func (s *Store) observeCurrent(id string) (catalog.Record, bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), enabledObserveTimeout)
	defer cancel()

	return s.readCurrentContext(ctx, id)
}

// newEnabledTemp 生成不覆盖已有文件的状态临时路径。
func (s *Store) newEnabledTemp(id string) (string, error) {
	for range 8 {
		suffix := rand.Text()
		if !isTransactionID(suffix) {
			return "", fmt.Errorf("install: unexpected enabled state id %q", suffix)
		}
		logical := id + "/" + enabledTempPrefix + suffix + ".tmp"
		exists, err := s.pathExists(logical)
		if err != nil {
			return "", err
		}
		if !exists {
			return logical, nil
		}
	}

	return "", errors.New("install: could not allocate a unique enabled state temp")
}

// failEnabledBeforePublish 回收提交点前的状态临时文件。
func (s *Store) failEnabledBeforePublish(tempLogical string, cause error) (CommitResult, error) {
	cleanupErr := s.ops.remove(s.root, tempLogical)
	if cleanupErr == nil {
		return CommitResult{}, &CommitError{State: CommitNotCommitted, Committed: false, Err: cause}
	}
	s.markNeedsRecovery()

	return CommitResult{}, &CommitError{
		State:     CommitNotCommitted,
		Committed: false,
		Err:       errors.Join(cause, ErrNeedsRecovery, cleanupErr),
	}
}

// finishEnabled 在 current 发布后更新内存快照并回收本次状态临时文件。
func (s *Store) finishEnabled(record catalog.Record, tempLogical string, cause error) (CommitResult, error) {
	result := CommitResult{Record: record.Clone(), Committed: true}
	var errs []error
	if cause != nil {
		errs = append(errs, cause)
	}
	if err := s.publishSnapshot(record); err != nil {
		s.markNeedsRecovery()
		errs = append(errs, fmt.Errorf("update catalog snapshot: %w", err))
	}
	if err := s.ops.remove(s.root, tempLogical); err != nil {
		s.markNeedsRecovery()
		errs = append(errs, fmt.Errorf("remove enabled temp: %w", err))
	}
	if len(errs) > 0 {
		return result, &CommitError{
			State:     CommitPublished,
			Committed: true,
			Err:       errors.Join(errs...),
		}
	}

	return result, nil
}

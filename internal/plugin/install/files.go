package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
)

// storeOperations 汇总 Store 对文件系统的最小写操作。
//
// 这些函数只接收安装根内的逻辑路径；默认实现先做本地化与根约束。测试可
// 替换单个函数以稳定注入故障，而不新增公开的移动/删除接口。
type storeOperations struct {
	writeFile  func(root *os.Root, logical string, data []byte) error
	createFile func(root *os.Root, logical string, data []byte) (bool, error)
	syncTree   func(ctx context.Context, root *os.Root, logical string) error
	rename     func(root *os.Root, oldLogical, newLogical string) error
	replace    func(root *os.Root, tempLogical, currentLogical string) error
	remove     func(root *os.Root, logical string) error
	removeAll  func(root *os.Root, logical string) error
}

// defaultStoreOperations 返回真实文件系统实现。
func defaultStoreOperations() storeOperations {
	return storeOperations{
		writeFile:  writeMetadataFile,
		createFile: createMetadataFile,
		syncTree:   syncStagingTree,
		rename:     renameEntry,
		replace:    replaceCurrentFile,
		remove:     removeEntry,
		removeAll:  removeTree,
	}
}

// localizeLogical 把安装根内的逻辑路径映射为平台本地相对路径。
func localizeLogical(logical string) (string, error) {
	if logical == "" {
		return "", fmt.Errorf("%w: empty path", ErrInvalidMetadata)
	}

	local, err := filepath.Localize(logical)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %w", ErrInvalidMetadata, logical, err)
	}
	if !filepath.IsLocal(local) {
		return "", fmt.Errorf("%w: %q is not local", ErrInvalidMetadata, logical)
	}

	return local, nil
}

// readMetadataFile 有界读取安装根内的普通元数据文件。
//
// 先 Lstat 拒绝符号链接和非普通文件，再限制声明大小与实际读取字节数。
// os.Root 约束路径不能逃逸安装根，但它不是 OS 级沙箱，也不消除同一用户
// 并发修改目录的 TOCTOU。
func readMetadataFile(root *os.Root, logical string) ([]byte, error) {
	local, err := localizeLogical(logical)
	if err != nil {
		return nil, err
	}

	info, err := root.Lstat(local)
	if err != nil {
		return nil, err
	}
	if iconPathUnsafe(info) || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %q is not a safe regular file", ErrUnsafeMetadata, logical)
	}
	if info.Size() < 0 || info.Size() > maxMetadataFileBytes {
		return nil, fmt.Errorf("%w: %q has %d bytes", ErrMetadataLimit, logical, info.Size())
	}

	file, err := root.Open(local)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, maxMetadataFileBytes+1))
	closeErr := file.Close()
	if readErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if len(data) > maxMetadataFileBytes {
		return nil, fmt.Errorf("%w: %q exceeds %d bytes", ErrMetadataLimit, logical, maxMetadataFileBytes)
	}

	return data, nil
}

// readDirLimited 读取目录并限制条目数量；超过上限时整体失败。
func readDirLimited(root *os.Root, logical string, limit int) ([]os.DirEntry, error) {
	local, err := localizeLogical(logical)
	if err != nil {
		return nil, err
	}

	dir, err := root.Open(local)
	if err != nil {
		return nil, err
	}
	entries, readErr := dir.ReadDir(limit + 1)
	closeErr := dir.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, errors.Join(readErr, closeErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	if len(entries) > limit {
		return nil, fmt.Errorf("%w: directory %q has more than %d entries", ErrMetadataLimit, logical, limit)
	}

	return entries, nil
}

// writeMetadataFile 以独占方式写入普通元数据文件，并在关闭前 Sync。
//
// 失败时调用方负责按精确路径回收本事务文件；本函数不做模式匹配删除。
func writeMetadataFile(root *os.Root, logical string, data []byte) error {
	_, err := createMetadataFile(root, logical, data)
	return err
}

// createMetadataFile 同时返回独占创建结果；创建失败时调用方不得删除同名已有文件。
// 已创建后的写入、同步或关闭失败仍返回 true，供调用方按精确路径清理自己的文件。
func createMetadataFile(root *os.Root, logical string, data []byte) (bool, error) {
	local, err := localizeLogical(logical)
	if err != nil {
		return false, err
	}

	file, err := root.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false, err
	}
	_, writeErr := file.Write(data)
	syncErr := file.Sync()
	closeErr := file.Close()

	return true, errors.Join(writeErr, syncErr, closeErr)
}

// syncStagingTree 同步暂存目录中的普通文件，并拒绝符号链接或特殊文件。
//
// 同步只降低本机缓存丢失风险；它不构成断电一致性或跨资源原子事务保证。
func syncStagingTree(ctx context.Context, root *os.Root, logical string) error {
	if err := validateStagingLogical(logical); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	count := 0
	err := fs.WalkDir(root.FS(), logical, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		count++
		if count > maxStagingEntries {
			return fmt.Errorf("%w: staging has more than %d entries", ErrMetadataLimit, maxStagingEntries)
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: staging entry %q is a symlink", ErrUnsafeMetadata, name)
		}
		if entry.IsDir() {
			return nil
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%w: staging entry %q is not a regular file", ErrUnsafeMetadata, name)
		}

		local, err := localizeLogical(name)
		if err != nil {
			return err
		}
		// Windows 的 FlushFileBuffers 要求句柄具有写权限；暂存文件由本事务
		// 创建，用读写方式打开不会修改内容。
		file, err := root.OpenFile(local, os.O_RDWR, 0)
		if err != nil {
			return fmt.Errorf("install: open staged file %q: %w", name, err)
		}
		syncErr := file.Sync()
		closeErr := file.Close()
		if syncErr != nil || closeErr != nil {
			var errs []error
			if syncErr != nil {
				errs = append(errs, fmt.Errorf("install: sync staged file %q: %w", name, syncErr))
			}
			if closeErr != nil {
				errs = append(errs, fmt.Errorf("install: close staged file %q: %w", name, closeErr))
			}

			return errors.Join(errs...)
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("install: sync staging: %w", err)
	}

	return nil
}

// renameEntry 在安装根内重命名目录，不覆盖已有目标。
func renameEntry(root *os.Root, oldLogical, newLogical string) error {
	oldLocal, err := localizeLogical(oldLogical)
	if err != nil {
		return err
	}
	newLocal, err := localizeLogical(newLogical)
	if err != nil {
		return err
	}

	return root.Rename(oldLocal, newLocal)
}

// removeEntry 删除安装根内的单个普通文件；不存在视为成功。
//
// 只接受普通文件，拒绝符号链接、目录或特殊文件，避免把未知证据当成可删
// 内容。调用方必须传入已经绑定事务身份的精确路径。
func removeEntry(root *os.Root, logical string) error {
	local, err := localizeLogical(logical)
	if err != nil {
		return err
	}

	info, err := root.Lstat(local)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %q is a symlink", ErrUnsafeMetadata, logical)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %q is not a regular file", ErrUnsafeMetadata, logical)
	}

	return root.Remove(local)
}

// removeTree 删除安装根内的已知目录树；不存在视为成功。
//
// 只接受真实目录，拒绝符号链接，避免跟随到安装根之外。调用方必须传入
// 由已验证事务记录绑定的路径。
func removeTree(root *os.Root, logical string) error {
	local, err := localizeLogical(logical)
	if err != nil {
		return err
	}

	info, err := root.Lstat(local)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %q is a symlink", ErrUnsafeMetadata, logical)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %q is not a directory", ErrUnsafeMetadata, logical)
	}

	return root.RemoveAll(local)
}

// verifyResourceNoSymlink 确认包内资源是普通文件且不是符号链接。
func verifyResourceNoSymlink(root *os.Root, logical string, requireNonEmpty bool, missing, invalid error) error {
	local, err := localizeResource(logical)
	if err != nil {
		return fmt.Errorf("%w: %q: %w", invalid, logical, err)
	}

	info, err := root.Lstat(local)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %q", missing, logical)
		}

		return fmt.Errorf("install: stat resource %q: %w", logical, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%w: %q", invalid, logical)
	}
	if requireNonEmpty && info.Size() <= 0 {
		return fmt.Errorf("%w: %q", invalid, logical)
	}

	return nil
}

// validateStagingLogical 确认逻辑暂存路径是 staging 直属子目录。
func validateStagingLogical(staging string) error {
	prefix := stagingDirname + "/"
	if len(staging) <= len(prefix) || staging[:len(prefix)] != prefix {
		return fmt.Errorf("%w: staging %q must be under %q", ErrInvalidMetadata, staging, stagingDirname)
	}

	rest := staging[len(prefix):]
	if rest == "" || containsSeparator(rest) {
		return fmt.Errorf("%w: staging %q must be a direct child", ErrInvalidMetadata, staging)
	}
	if len(rest) < len(stagingPattern) || rest[:len(stagingPattern)] != stagingPattern {
		return fmt.Errorf("%w: staging %q lacks prefix %q", ErrInvalidMetadata, staging, stagingPattern)
	}

	normalized, err := archive.NormalizePath(staging)
	if err != nil {
		return fmt.Errorf("%w: staging %q: %w", ErrInvalidMetadata, staging, err)
	}
	if normalized != staging {
		return fmt.Errorf("%w: staging %q is not canonical", ErrInvalidMetadata, staging)
	}

	return nil
}

// containsSeparator 判断值是否包含逻辑或平台路径分隔符。
func containsSeparator(value string) bool {
	for _, r := range value {
		if r == '/' || r == '\\' {
			return true
		}
	}

	return false
}

// validateSingleSegment 确认值是单个规范路径段。
func validateSingleSegment(value string) error {
	if value == "" || value == "." || value == ".." || containsSeparator(value) {
		return fmt.Errorf("%w: %q must be a single path segment", ErrInvalidMetadata, value)
	}

	normalized, err := archive.NormalizePath(value)
	if err != nil {
		return fmt.Errorf("%w: %q: %w", ErrInvalidMetadata, value, err)
	}
	if normalized != value {
		return fmt.Errorf("%w: %q is not canonical", ErrInvalidMetadata, value)
	}

	return nil
}

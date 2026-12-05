package archive

import (
	"archive/zip"
	"compress/flate"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// copyBufferSize 是解包时按块检查上下文和计数的缓冲区大小。
const copyBufferSize = 32 * 1024

// Extract 将归档内容解包到 root 指向的新空目录。
//
// root 必须是调用方新建、可信且当前为空的目录；Extract 不负责创建、清理或
// 回滚该目录，失败时由调用方删除整个暂存目录。文件以 O_EXCL 创建，不覆盖
// 已有文件；函数不执行任何包内内容。
//
// 解包先创建全部目录再写文件，路径经 filepath.Localize 映射并由 os.Root
// 约束在根目录内。文件流按实际读取字节计数并读到 EOF，校验 ZIP CRC（不忽略
// 期望 CRC 为 0 的条目），按块检查 ctx，并传播 IO、关闭、损坏与超限错误。
//
// os.Root 不能对抗同一用户下并发修改目录的其他程序，也不能消除所有 TOCTOU
// 场景；本函数不把解包描述为 OS 级安全隔离。
func (a *Archive) Extract(ctx context.Context, root *os.Root) error {
	if a == nil || a.src == nil {
		return fmt.Errorf("%w: nil archive", ErrInvalidArchive)
	}
	if root == nil {
		return fmt.Errorf("%w: nil root", ErrInvalidArchive)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	// 解包阶段复用 Open 的 ReaderAt，但改用调用方的上下文并关闭目录预算。
	a.src.setContext(ctx)

	if err := a.createDirectories(ctx, root); err != nil {
		return err
	}

	var total uint64
	for _, entry := range a.entries {
		if entry.dir {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		written, err := a.extractFile(ctx, root, entry, total)
		if err != nil {
			return err
		}
		total += written
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return nil
}

// createDirectories 先创建显式目录条目和文件路径隐含的父目录。
func (a *Archive) createDirectories(ctx context.Context, root *os.Root) error {
	for _, entry := range a.entries {
		if err := ctx.Err(); err != nil {
			return err
		}

		local, err := localizePath(entry.path)
		if err != nil {
			return err
		}
		if entry.dir {
			if err := root.MkdirAll(local, 0o755); err != nil {
				return fmt.Errorf("archive: create directory %q: %w", entry.path, err)
			}

			continue
		}

		parent := filepath.Dir(local)
		if parent == "." {
			continue
		}
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return fmt.Errorf("archive: create parent directory for %q: %w", entry.path, err)
		}
	}

	return nil
}

// extractFile 解包单个文件并返回实际写入字节数。
func (a *Archive) extractFile(ctx context.Context, root *os.Root, entry archiveEntry, totalSoFar uint64) (uint64, error) {
	local, err := localizePath(entry.path)
	if err != nil {
		return 0, err
	}

	file, err := root.OpenFile(local, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return 0, fmt.Errorf("%w: %q: %w", ErrEntryExists, entry.path, err)
		}

		return 0, fmt.Errorf("archive: create file %q: %w", entry.path, err)
	}

	reader, err := entry.file.Open()
	if err != nil {
		closeErr := file.Close()
		openErr := classifyEntryError(entry.path, err)
		if closeErr != nil {
			return 0, errors.Join(openErr, fmt.Errorf("archive: close file %q: %w", entry.path, closeErr))
		}

		return 0, openErr
	}

	written, copyErr := copyEntry(ctx, file, reader, entry, a.limits, totalSoFar)
	readCloseErr := reader.Close()
	fileCloseErr := file.Close()

	if copyErr != nil {
		return written, joinCloseErrors(copyErr, entry.path, readCloseErr, fileCloseErr)
	}
	if readCloseErr != nil {
		return written, fmt.Errorf("archive: close entry %q: %w", entry.path, readCloseErr)
	}
	if fileCloseErr != nil {
		return written, fmt.Errorf("archive: close file %q: %w", entry.path, fileCloseErr)
	}

	return written, nil
}

// joinCloseErrors 在保留主错误的同时附带读取流和文件的关闭错误。
func joinCloseErrors(primary error, path string, readErr, fileErr error) error {
	errs := []error{primary}
	if readErr != nil {
		errs = append(errs, fmt.Errorf("archive: close entry %q: %w", path, readErr))
	}
	if fileErr != nil {
		errs = append(errs, fmt.Errorf("archive: close file %q: %w", path, fileErr))
	}

	return errors.Join(errs...)
}

// copyEntry 按块读取条目，写入目标并校验声明大小与 CRC。
func copyEntry(ctx context.Context, dst io.Writer, src io.Reader, entry archiveEntry, limits Limits, totalSoFar uint64) (uint64, error) {
	buffer := make([]byte, copyBufferSize)
	hasher := crc32.NewIEEE()
	var written uint64
	emptyReads := 0

	for {
		if err := ctx.Err(); err != nil {
			return written, err
		}

		n, readErr := src.Read(buffer)
		if n < 0 || n > len(buffer) {
			return written, fmt.Errorf("archive: read entry %q: invalid read count %d", entry.path, n)
		}
		if n == 0 && readErr == nil {
			emptyReads++
			if emptyReads >= 100 {
				return written, fmt.Errorf("archive: read entry %q: %w", entry.path, io.ErrNoProgress)
			}
		} else {
			emptyReads = 0
		}
		if n > 0 {
			chunk := buffer[:n]
			written += uint64(n)

			if written > uint64(limits.FileBytes) {
				return written, &LimitError{Limit: "file_bytes", Value: written, Max: uint64(limits.FileBytes)}
			}
			if totalSoFar > uint64(limits.TotalBytes) || written > uint64(limits.TotalBytes)-totalSoFar {
				return written, &LimitError{Limit: "total_bytes", Value: saturatingAdd(totalSoFar, written), Max: uint64(limits.TotalBytes)}
			}

			if err := writeFull(dst, chunk); err != nil {
				return written, fmt.Errorf("archive: write entry %q: %w", entry.path, err)
			}
			hasher.Write(chunk)
		}

		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return written, classifyCopyError(entry.path, readErr)
		}
	}

	if err := ctx.Err(); err != nil {
		return written, err
	}

	// 实际字节数必须与头声明一致；否则 ZIP 结构已损坏。
	if written != entry.file.UncompressedSize64 {
		return written, fmt.Errorf("%w: entry %q wrote %d bytes, header declares %d", ErrCorruptArchive, entry.path, written, entry.file.UncompressedSize64)
	}
	// 标准库在没有数据描述符且期望 CRC 为 0 时会跳过校验，这里始终比较，
	// 避免把期望 CRC 为 0 当成“无需校验”。CRC 只用于发现损坏，不是认证。
	if sum := hasher.Sum32(); sum != entry.file.CRC32 {
		return written, fmt.Errorf("%w: entry %q CRC32 mismatch: got %08x, want %08x", ErrCorruptArchive, entry.path, sum, entry.file.CRC32)
	}

	return written, nil
}

// writeFull 写完整块数据，处理短写。
func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}

	return nil
}

// localizePath 把规范化逻辑路径映射为当前操作系统的本地相对路径。
func localizePath(logical string) (string, error) {
	local, err := filepath.Localize(logical)
	if err != nil {
		return "", fmt.Errorf("%w: cannot localize path %q: %w", ErrInvalidPath, logical, err)
	}
	if !filepath.IsLocal(local) {
		return "", fmt.Errorf("%w: path %q is not local", ErrInvalidPath, logical)
	}

	return local, nil
}

// classifyEntryError 将打开条目的错误归入不支持、损坏等稳定类别。
func classifyEntryError(path string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, ErrLimitExceeded) {
		return err
	}
	if errors.Is(err, zip.ErrAlgorithm) {
		return fmt.Errorf("%w: entry %q: %w", ErrUnsupportedArchive, path, err)
	}
	if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) ||
		errors.Is(err, ErrInvalidArchive) {
		return fmt.Errorf("%w: entry %q: %w", ErrCorruptArchive, path, err)
	}

	return fmt.Errorf("archive: open entry %q: %w", path, err)
}

// classifyCopyError 将读取条目时的错误归入取消、损坏等稳定类别。
func classifyCopyError(path string, err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, ErrLimitExceeded) {
		return err
	}

	var corruptInput flate.CorruptInputError
	if errors.As(err, &corruptInput) {
		return fmt.Errorf("%w: entry %q: %w", ErrCorruptArchive, path, err)
	}
	if errors.Is(err, zip.ErrChecksum) || errors.Is(err, zip.ErrFormat) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, ErrInvalidArchive) {
		return fmt.Errorf("%w: entry %q: %w", ErrCorruptArchive, path, err)
	}

	return fmt.Errorf("archive: read entry %q: %w", path, err)
}

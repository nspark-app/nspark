package project

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
)

// zipEpoch 是固定的 ZIP 修改时间，保证同一输入重复打包的元数据稳定。
var zipEpoch = time.Date(1980, time.January, 1, 0, 0, 0, 0, time.UTC)

// writePackageArchive 以 Store 方法写入普通 ZIP，并限制实际归档字节数。
//
// 成员按调用方排序后的名称写入，统一使用 0644 普通文件和固定时间；不写
// 签名、manifest.files 或哈希表。文件在关闭前 Sync，错误时由调用方删除暂存。
func writePackageArchive(
	ctx context.Context,
	path string,
	root *os.Root,
	files []packFile,
	limits archive.Limits,
) (retErr error) {
	out, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return fmt.Errorf("%w: create staging archive: %w", ErrInvalidOutput, err)
	}
	outClosed := false
	defer func() {
		if outClosed {
			return
		}
		if closeErr := out.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close staging archive: %w", closeErr))
		}
	}()

	meter := &limitedWriter{writer: out, limit: limits.ArchiveBytes}
	writer := zip.NewWriter(meter)
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}

		header := &zip.FileHeader{
			Name:     file.name,
			Method:   zip.Store,
			Modified: zipEpoch,
		}
		header.SetMode(0o644)
		member, err := writer.CreateHeader(header)
		if err != nil {
			return fmt.Errorf("write archive member %q: %w", file.name, err)
		}

		if file.data != nil {
			if err := writeAll(ctx, member, file.data); err != nil {
				return fmt.Errorf("write archive member %q: %w", file.name, err)
			}

			continue
		}
		if err := copyResource(ctx, member, root, file, limits); err != nil {
			return err
		}
	}
	if err := writer.Close(); err != nil {
		return fmt.Errorf("close archive: %w", err)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("sync archive: %w", err)
	}
	closeErr := out.Close()
	outClosed = true
	if closeErr != nil {
		return fmt.Errorf("close archive: %w", closeErr)
	}

	return nil
}

// copyResource 再次打开资源并核对声明大小，随后按实际读取字节写入归档。
func copyResource(
	ctx context.Context,
	dst io.Writer,
	root *os.Root,
	file packFile,
	limits archive.Limits,
) error {
	source, info, err := openNoLinks(root, file.name)
	if err != nil {
		return fmt.Errorf("%w: resource %q: %w", ErrUnsafeResource, file.name, err)
	}
	if info.Size() != file.size {
		return errors.Join(
			fmt.Errorf("%w: resource %q changed size from %d to %d",
				ErrUnsafeResource, file.name, file.size, info.Size()),
			source.Close(),
		)
	}
	if info.Size() > limits.FileBytes {
		return errors.Join(
			fmt.Errorf("%w: resource %q is %d bytes, limit %d",
				ErrLimitExceeded, file.name, info.Size(), limits.FileBytes),
			source.Close(),
		)
	}

	copyErr := copyBounded(ctx, dst, source, info.Size())
	return errors.Join(copyErr, source.Close())
}

// copyBounded 按声明大小读取文件；实际字节不得超出声明值或提前结束。
func copyBounded(ctx context.Context, dst io.Writer, src io.Reader, size int64) error {
	buffer := make([]byte, 32*1024)
	var read int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		n, err := src.Read(buffer)
		if n > 0 {
			read += int64(n)
			if read > size {
				return fmt.Errorf("%w: resource grew beyond %d bytes", ErrLimitExceeded, size)
			}
			if writeErr := writeAll(ctx, dst, buffer[:n]); writeErr != nil {
				return writeErr
			}
		}
		if errors.Is(err, io.EOF) {
			if read != size {
				return fmt.Errorf("%w: resource changed size to %d, expected %d", ErrUnsafeResource, read, size)
			}

			return nil
		}
		if err != nil {
			return err
		}
	}
}

// publishExclusive 以 O_EXCL 创建最终输出，并复制已复核的暂存归档。
func publishExclusive(ctx context.Context, source, output string, limit int64) (retErr error) {
	in, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("%w: open staged archive: %w", ErrInvalidOutput, err)
	}
	inClosed := false
	defer func() {
		if inClosed {
			return
		}
		if closeErr := in.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("close staged archive: %w", closeErr))
		}
	}()

	out, err := os.OpenFile(output, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %q", ErrOutputExists, output)
		}

		return fmt.Errorf("%w: create output %q: %w", ErrInvalidOutput, output, err)
	}
	outClosed := false
	published := false
	defer func() {
		if !outClosed {
			if closeErr := out.Close(); closeErr != nil {
				retErr = errors.Join(retErr, fmt.Errorf("close output: %w", closeErr))
			}
		}
		if published {
			return
		}
		// 发布失败只删除本次 O_EXCL 创建的部分文件。
		if removeErr := os.Remove(output); removeErr != nil && !errors.Is(removeErr, fs.ErrNotExist) {
			retErr = errors.Join(retErr,
				fmt.Errorf("%w: remove partial output %q: %w", ErrCleanup, output, removeErr))
		}
	}()

	meter := &limitedWriter{writer: out, limit: limit}
	if err := copyStream(ctx, meter, in); err != nil {
		return err
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("sync output: %w", err)
	}
	closeErr := out.Close()
	outClosed = true
	if closeErr != nil {
		return fmt.Errorf("close output: %w", closeErr)
	}
	inCloseErr := in.Close()
	inClosed = true
	if inCloseErr != nil {
		return fmt.Errorf("close staged archive: %w", inCloseErr)
	}
	published = true

	return nil
}

// copyStream 按块复制并在每块前检查取消。
func copyStream(ctx context.Context, dst io.Writer, src io.Reader) error {
	buffer := make([]byte, 32*1024)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		n, err := src.Read(buffer)
		if n > 0 {
			if writeErr := writeAll(ctx, dst, buffer[:n]); writeErr != nil {
				return writeErr
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// writeAll 写完整块，并在每次写入前检查取消。
func writeAll(ctx context.Context, dst io.Writer, data []byte) error {
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}

		n, err := dst.Write(data)
		if err != nil {
			return err
		}
		if n <= 0 || n > len(data) {
			return io.ErrShortWrite
		}
		data = data[n:]
	}

	return nil
}

// limitedWriter 在写入前拒绝超过归档字节上限的输出。
type limitedWriter struct {
	writer  io.Writer
	limit   int64
	written int64
}

// Write 实现 io.Writer，并阻止越过调用方声明的归档上限。
func (w *limitedWriter) Write(data []byte) (int, error) {
	if int64(len(data)) > w.limit-w.written {
		return 0, fmt.Errorf("%w: archive exceeds %d bytes", ErrLimitExceeded, w.limit)
	}

	n, err := w.writer.Write(data)
	w.written += int64(n)

	return n, err
}

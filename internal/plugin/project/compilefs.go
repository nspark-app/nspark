package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sync"
)

// compileFS 是交给 NSGo bundler 的有界只读文件系统。
//
// 它通过 os.Root 读取项目，逐段拒绝链接，并在每次实际读取时检查上下文、
// 单文件 4 MiB、累计 32 MiB 和最多 4096 次普通文件打开。限额只在本次编译
// 期间持有，不建立长期状态。
//
// bundler 的 resolve/setupScript 会把部分探测错误（包括可选 nsgo.yaml 的
// 读取错误）当作“不存在”忽略，fs.ReadFile 也不返回 Close 错误。因此本
// 文件系统把除 fs.ErrNotExist 以外的读取、预算、取消、安全与关闭错误记录
// 在本次调用内，编译返回后由 finish 统一汇总并释放剩余句柄。
type compileFS struct {
	ctx  context.Context
	root *os.Root

	mu     sync.Mutex
	reads  int
	total  int64
	open   map[*os.File]struct{}
	errs   []error
	closed bool
}

var (
	_ fs.FS     = (*compileFS)(nil)
	_ fs.StatFS = (*compileFS)(nil)
)

// newCompileFS 创建本次编译使用的有界文件系统。
func newCompileFS(ctx context.Context, root *os.Root) *compileFS {
	if ctx == nil {
		ctx = context.Background()
	}

	return &compileFS{
		ctx:  ctx,
		root: root,
		open: make(map[*os.File]struct{}),
	}
}

// Open 打开根内的普通文件或目录。
func (c *compileFS) Open(name string) (fs.File, error) {
	if err := c.ctx.Err(); err != nil {
		c.record(err)

		return nil, err
	}

	if name == "." {
		return c.trackedOpen(".")
	}
	normalized, err := validateCompilePath(name)
	if err != nil {
		c.record(err)

		return nil, err
	}

	info, err := statNoLinks(c.root, normalized)
	if err != nil {
		c.record(err)

		return nil, err
	}
	if info.IsDir() {
		return c.trackedOpenLog(normalized)
	}
	if !info.Mode().IsRegular() {
		err = fmt.Errorf("%w: %q is not a regular file", ErrUnsafePath, normalized)
		c.record(err)

		return nil, err
	}
	if info.Size() < 0 || info.Size() > maxCompileFileBytes {
		err = fmt.Errorf("%w: source file %q declares %d bytes, limit %d",
			ErrLimitExceeded, normalized, info.Size(), maxCompileFileBytes)
		c.record(err)

		return nil, err
	}

	if err := c.reserveRead(); err != nil {
		c.record(err)

		return nil, err
	}
	local, err := localizeLogical(normalized)
	if err != nil {
		err = fmt.Errorf("%w: %q: %w", ErrUnsafePath, normalized, err)
		c.record(err)

		return nil, err
	}
	file, err := c.root.Open(local)
	if err != nil {
		c.record(err)

		return nil, err
	}

	// 打开后的句柄再次确认类型与大小，避免把检查到的路径与实际读取分离。
	opened, err := file.Stat()
	if err != nil {
		err = wrapCloseError(err, file)
		c.record(err)

		return nil, err
	}
	if isLinkOrReparse(opened) || !opened.Mode().IsRegular() {
		err = wrapCloseError(
			fmt.Errorf("%w: %q changed to a non-regular file", ErrUnsafePath, normalized),
			file,
		)
		c.record(err)

		return nil, err
	}
	if opened.Size() > maxCompileFileBytes {
		err = wrapCloseError(
			fmt.Errorf("%w: source file %q is %d bytes, limit %d",
				ErrLimitExceeded, normalized, opened.Size(), maxCompileFileBytes),
			file,
		)
		c.record(err)

		return nil, err
	}

	c.track(file)

	return &compileFile{File: file, fsys: c}, nil
}

// Stat 返回根内路径的信息，不消耗文件读取预算。
func (c *compileFS) Stat(name string) (fs.FileInfo, error) {
	if err := c.ctx.Err(); err != nil {
		c.record(err)

		return nil, err
	}
	if name == "." {
		info, err := c.root.Stat(".")
		c.record(err)

		return info, err
	}

	normalized, err := validateCompilePath(name)
	if err != nil {
		c.record(err)

		return nil, err
	}

	info, err := statNoLinks(c.root, normalized)
	if err != nil {
		c.record(err)

		return nil, err
	}

	return info, nil
}

// trackedOpen 打开根内目录并登记句柄，便于编译返回后统一释放。
func (c *compileFS) trackedOpen(name string) (fs.File, error) {
	file, err := c.root.Open(name)
	if err != nil {
		c.record(err)

		return nil, err
	}
	c.track(file)

	// 目录也要经过包装的 Close，避免调用方关闭后 finish 再次关闭同一句柄。
	return &compileHandle{File: file, fsys: c}, nil
}

// trackedOpenLog 按逻辑路径打开目录并登记句柄。
func (c *compileFS) trackedOpenLog(logical string) (fs.File, error) {
	local, err := localizeLogical(logical)
	if err != nil {
		err = fmt.Errorf("%w: %q: %w", ErrUnsafePath, logical, err)
		c.record(err)

		return nil, err
	}

	return c.trackedOpen(local)
}

// track 登记一个待释放的文件或目录句柄。
func (c *compileFS) track(file *os.File) {
	c.mu.Lock()
	c.open[file] = struct{}{}
	c.mu.Unlock()
}

// forget 移除已关闭的句柄。
func (c *compileFS) forget(file *os.File) {
	c.mu.Lock()
	delete(c.open, file)
	c.mu.Unlock()
}

// record 记录不可忽略的编译文件系统错误。
//
// fs.ErrNotExist 是 bundler 正常探测缺失模块的结果，不应变成致命错误。
func (c *compileFS) record(err error) {
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return
	}

	c.mu.Lock()
	c.errs = append(c.errs, err)
	c.mu.Unlock()
}

// reserveRead 计入一次普通文件打开，超过上限时拒绝。
func (c *compileFS) reserveRead() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.reads++
	if c.reads > maxCompileReads {
		return fmt.Errorf("%w: compilation opened more than %d files", ErrLimitExceeded, maxCompileReads)
	}

	return nil
}

// finish 释放剩余句柄并汇总本次编译记录的全部不可忽略错误。
//
// 正常编译结束后通常没有剩余句柄；若 bundler 因错误提前返回，这里仍会关闭
// 它未关闭的文件。重复调用只会返回同一批错误。
func (c *compileFS) finish() error {
	c.mu.Lock()
	if c.closed {
		err := errors.Join(c.errs...)
		c.mu.Unlock()

		return err
	}
	c.closed = true
	remaining := make([]*os.File, 0, len(c.open))
	for file := range c.open {
		remaining = append(remaining, file)
	}
	c.mu.Unlock()

	var closeErrs []error
	for _, file := range remaining {
		if err := file.Close(); err != nil {
			closeErrs = append(closeErrs, fmt.Errorf("close compile handle %q: %w", file.Name(), err))
		}
		c.forget(file)
	}

	c.mu.Lock()
	err := errors.Join(append(c.errs, closeErrs...)...)
	c.mu.Unlock()

	return err
}

// compileHandle 是登记的目录句柄；Close、Read 与 ReadDir 都经过 compileFS。
//
// 嵌入的 *os.File 会让目录读取和列举绕过 compileFS.record；这里显式包装，
// 使 bundler 忽略的目录读取错误仍由 finish 汇总。
type compileHandle struct {
	*os.File

	fsys *compileFS
}

// Close 关闭目录、撤销句柄登记并记录关闭错误。
func (h *compileHandle) Close() error {
	return h.fsys.closeTracked(h.File)
}

// Read 包装目录读取，检查上下文并记录除 io.EOF 外的错误。
//
// fs.ReadFile 对目录打开后会调用 Read；该错误通常无法被 fs.ReadFile 忽略
// 之外的调用方看到，因此必须在此留下记录。
func (h *compileHandle) Read(p []byte) (int, error) {
	if err := h.fsys.ctx.Err(); err != nil {
		h.fsys.record(err)

		return 0, err
	}

	n, err := h.File.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("read compile directory %q: %w", h.Name(), err)
		h.fsys.record(err)
	}

	return n, err
}

// ReadDir 包装目录列举，检查上下文并记录除 io.EOF 外的错误。
func (h *compileHandle) ReadDir(n int) ([]fs.DirEntry, error) {
	if err := h.fsys.ctx.Err(); err != nil {
		h.fsys.record(err)

		return nil, err
	}

	entries, err := h.File.ReadDir(n)
	if err != nil && !errors.Is(err, io.EOF) {
		err = fmt.Errorf("read compile directory %q: %w", h.Name(), err)
		h.fsys.record(err)
	}

	return entries, err
}

// closeTracked 关闭已登记句柄，避免 finish 之后重复关闭同一句柄。
func (c *compileFS) closeTracked(file *os.File) error {
	err := file.Close()
	c.forget(file)
	if err != nil {
		c.record(fmt.Errorf("close compile handle %q: %w", file.Name(), err))
	}

	return err
}

// compileFile 统计实际读取字节并在超限时立即失败。
type compileFile struct {
	*os.File

	fsys *compileFS
	read int64
}

// Read 读取文件并检查单文件与累计字节预算。
func (f *compileFile) Read(p []byte) (int, error) {
	if err := f.fsys.ctx.Err(); err != nil {
		f.fsys.record(err)

		return 0, err
	}

	n, err := f.File.Read(p)
	if n <= 0 {
		if err != nil && !errors.Is(err, io.EOF) {
			f.fsys.record(err)
		}

		return n, err
	}

	f.fsys.mu.Lock()
	f.read += int64(n)
	f.fsys.total += int64(n)
	fileOver := f.read > maxCompileFileBytes
	totalOver := f.fsys.total > maxCompileTotalBytes
	f.fsys.mu.Unlock()

	if fileOver {
		err = fmt.Errorf("%w: source file %q exceeded %d bytes", ErrLimitExceeded, f.Name(), maxCompileFileBytes)
		f.fsys.record(err)

		return 0, err
	}
	if totalOver {
		err = fmt.Errorf("%w: compilation read exceeded %d bytes", ErrLimitExceeded, maxCompileTotalBytes)
		f.fsys.record(err)

		return 0, err
	}
	if err != nil && !errors.Is(err, io.EOF) {
		f.fsys.record(err)
	}

	return n, err
}

// Close 关闭文件、撤销句柄登记并记录关闭错误。
//
// fs.ReadFile 等标准库辅助函数不会返回 Close 错误，因此关闭失败必须在这里
// 留下记录，由 finish 汇总。
func (f *compileFile) Close() error {
	return f.fsys.closeTracked(f.File)
}

// validateCompilePath 校验 bundler 传入的 fs 路径形态。
func validateCompilePath(name string) (string, error) {
	if !fs.ValidPath(name) {
		return "", fmt.Errorf("%w: %q is not a valid fs path", ErrUnsafePath, name)
	}

	return canonicalExistingPath(name)
}

// wrapCloseError 关闭文件并把关闭错误与原始错误合并。
func wrapCloseError(err error, file *os.File) error {
	return errors.Join(err, file.Close())
}

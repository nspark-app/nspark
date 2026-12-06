package project

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// packFile 是待写入 .nspark 的一个成员。
//
// data 非 nil 表示清单或编译产物等生成内容；data 为 nil 表示从项目根读取的
// 图标或显式资源。size 是收集时看到的声明大小，实际写入还会逐块复核。
type packFile struct {
	name string
	size int64
	data []byte
}

// fileCollector 汇总本次打包成员并检查路径、大小和冲突。
//
// 它只在单次 Pack 调用期间持有，不建立长期索引，也不读取或执行内容。路径
// 冲突最终交给 archive.ValidateEntries 统一判断，避免在这里重复实现一套
// 大小写与隐式祖先规则。
type fileCollector struct {
	limits archive.Limits
	files  map[string]packFile
	total  int64

	// visited 是本次打包所有资源根、子目录与文件共享的访问计数。
	// 计数器属于收集器而不是单个目录遍历，避免多个显式根各自重置预算。
	visited int
}

// newFileCollector 创建带调用方限额的收集器。
func newFileCollector(limits archive.Limits) *fileCollector {
	return &fileCollector{
		limits: limits,
		files:  make(map[string]packFile),
	}
}

// add 加入一个成员；完全相同的逻辑文件只保留一次，大小与数量超限拒绝。
func (c *fileCollector) add(file packFile) error {
	normalized, err := canonicalExistingPath(file.name)
	if err != nil {
		return err
	}
	if normalized != file.name {
		return fmt.Errorf("%w: %q is not canonical", ErrResourceConflict, file.name)
	}
	if len(file.name) > c.limits.PathBytes {
		return fmt.Errorf("%w: path %q is %d bytes, limit %d",
			ErrLimitExceeded, file.name, len(file.name), c.limits.PathBytes)
	}
	if depth := pathDepth(file.name); depth > c.limits.Depth {
		return fmt.Errorf("%w: path %q has depth %d, limit %d",
			ErrLimitExceeded, file.name, depth, c.limits.Depth)
	}

	if file.data != nil {
		file.size = int64(len(file.data))
	}
	if file.size < 0 || file.size > c.limits.FileBytes {
		return fmt.Errorf("%w: file %q declares %d bytes, limit %d",
			ErrLimitExceeded, file.name, file.size, c.limits.FileBytes)
	}

	if existing, ok := c.files[file.name]; ok {
		if existing.data == nil && file.data == nil {
			return nil
		}

		return fmt.Errorf("%w: %q appears with generated and file content", ErrResourceConflict, file.name)
	}
	if len(c.files) >= c.limits.Entries {
		return fmt.Errorf("%w: package has more than %d entries", ErrLimitExceeded, c.limits.Entries)
	}
	if file.size > c.limits.TotalBytes-c.total {
		return fmt.Errorf("%w: package total %d + %d exceeds limit %d",
			ErrLimitExceeded, c.total, file.size, c.limits.TotalBytes)
	}

	c.files[file.name] = file
	c.total += file.size

	return nil
}

// reserveVisit 计入一次资源访问并在读取或下降前检查路径、深度与条目上限。
//
// 文件去重只影响最终包成员，不会退还或跳过这里的工作预算；同一资源被
// 多处重复扫描时仍按实际访问次数消耗共享上限。
func (c *fileCollector) reserveVisit(logical string) error {
	c.visited++
	if c.visited > c.limits.Entries {
		return fmt.Errorf("%w: resource walk visited more than %d entries",
			ErrLimitExceeded, c.limits.Entries)
	}
	if len(logical) > c.limits.PathBytes {
		return fmt.Errorf("%w: path %q is %d bytes, limit %d",
			ErrLimitExceeded, logical, len(logical), c.limits.PathBytes)
	}
	if depth := pathDepth(logical); depth > c.limits.Depth {
		return fmt.Errorf("%w: path %q has depth %d, limit %d",
			ErrLimitExceeded, logical, depth, c.limits.Depth)
	}

	return nil
}

// finish 复用 archive 的条目规则检查冲突，并返回按名称稳定排序的成员。
func (c *fileCollector) finish() ([]packFile, error) {
	names := make([]string, 0, len(c.files))
	for name := range c.files {
		names = append(names, name)
	}
	// 排序保证 ZIP 成员顺序稳定，不受 map 迭代或资源输入顺序影响。
	slices.Sort(names)

	entries := make([]*zip.File, 0, len(names))
	for _, name := range names {
		header := &zip.FileHeader{Name: name, Method: zip.Store}
		header.SetMode(0o644)
		entries = append(entries, &zip.File{FileHeader: *header})
	}
	// 生成清单/bundle、图标与显式资源统一复用正式归档规则：重复、Windows
	// 大小写冲突、隐式祖先大小写冲突与文件-子路径冲突都在写入前拒绝。
	if err := archive.ValidateEntries(entries); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrResourceConflict, err)
	}

	files := make([]packFile, 0, len(names))
	for _, name := range names {
		files = append(files, c.files[name])
	}

	return files, nil
}

// collectPackageFiles 汇总生成清单、编译产物、自动图标与显式资源。
func collectPackageFiles(
	ctx context.Context,
	root *os.Root,
	m manifest.Manifest,
	manifestData []byte,
	bundle string,
	resources []string,
	limits archive.Limits,
) ([]packFile, error) {
	collector := newFileCollector(limits)

	// 清单和 bundle 是生成路径，任何资源都不能用相同或大小写不同的名称覆盖。
	if err := collector.add(packFile{name: manifest.Filename, data: manifestData}); err != nil {
		return nil, err
	}
	if err := collector.add(packFile{name: m.Entry, data: []byte(bundle)}); err != nil {
		return nil, err
	}

	if m.Icon != "" {
		if strings.EqualFold(m.Icon, m.Entry) || strings.EqualFold(m.Icon, manifest.Filename) {
			return nil, fmt.Errorf("%w: icon %q conflicts with generated package files", ErrResourceConflict, m.Icon)
		}
		file, err := sourceFile(root, m.Icon)
		if err != nil {
			return nil, err
		}
		if err := collector.add(file); err != nil {
			return nil, err
		}
	}

	for _, raw := range resources {
		logical, err := canonicalResource(raw)
		if err != nil {
			return nil, err
		}
		if err := collectResource(ctx, root, logical, m.Entry, collector); err != nil {
			return nil, err
		}
	}

	return collector.finish()
}

// sourceFile 把一个自动收集的图标描述为待读取成员。
func sourceFile(root *os.Root, logical string) (packFile, error) {
	info, err := statNoLinks(root, logical)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return packFile{}, fmt.Errorf("%w: icon %q: %w", ErrMissingResource, logical, err)
		}

		return packFile{}, wrapResourceError(logical, err)
	}
	if !info.Mode().IsRegular() {
		return packFile{}, fmt.Errorf("%w: icon %q is not a regular file", ErrUnsafeResource, logical)
	}

	return packFile{name: logical, size: info.Size()}, nil
}

// collectResource 收集一个显式文件或递归收集一个目录。
func collectResource(ctx context.Context, root *os.Root, logical, entry string, collector *fileCollector) error {
	info, err := statNoLinks(root, logical)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %q: %w", ErrMissingResource, logical, err)
		}

		return wrapResourceError(logical, err)
	}

	if info.Mode().IsRegular() {
		// 单文件资源根同样消耗共享访问预算，重复显式声明不能免费绕过。
		if err := collector.reserveVisit(logical); err != nil {
			return err
		}
		if reservedResource(logical, entry) {
			return fmt.Errorf("%w: resource %q conflicts with generated package files", ErrResourceConflict, logical)
		}

		return collector.add(packFile{name: logical, size: info.Size()})
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: resource %q is not a regular file or directory", ErrUnsafeResource, logical)
	}

	return walkResourceDir(ctx, root, logical, entry, collector)
}

// resourceWalker 在单次资源收集内按批递归目录并执行访问预算。
//
// 空目录同样计入访问条目和深度，避免大量空目录或深层目录在到达文件前
// 逃避限制。所有边界都在读取下一批、Lstat 或递归下降之前检查。
type resourceWalker struct {
	ctx       context.Context
	root      *os.Root
	entry     string
	collector *fileCollector
}

// walkResourceDir 递归收集目录中的普通文件。
func walkResourceDir(ctx context.Context, root *os.Root, logical, entry string, collector *fileCollector) error {
	walker := &resourceWalker{
		ctx:       ctx,
		root:      root,
		entry:     entry,
		collector: collector,
	}

	err := walker.walk(logical)
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, ErrUnsafePath) || errors.Is(err, ErrUnsafeResource) ||
		errors.Is(err, ErrResourceConflict) || errors.Is(err, ErrLimitExceeded) {
		return err
	}

	return fmt.Errorf("%w: walk %q: %w", ErrInvalidResource, logical, err)
}

// walk 计入一个目录并递归其内容。
func (w *resourceWalker) walk(logical string) error {
	// 显式资源目录本身也受条目、路径与深度预算约束；否则一个深层空目录
	// 可以绕过限制而不产生任何文件条目。
	if err := w.reserve(logical); err != nil {
		return err
	}

	return w.walkReserved(logical)
}

// walkReserved 读取一个已计入预算的目录并递归子目录。
func (w *resourceWalker) walkReserved(logical string) (retErr error) {
	dir, err := w.openDir(logical)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := dir.Close(); closeErr != nil {
			retErr = errors.Join(retErr,
				fmt.Errorf("%w: close resource directory %q: %w", ErrInvalidResource, logical, closeErr))
		}
	}()

	for {
		if err := w.ctx.Err(); err != nil {
			return err
		}

		batch, readErr := dir.ReadDir(dirReadBatch)
		for _, entry := range batch {
			if err := w.ctx.Err(); err != nil {
				return err
			}

			child := path.Join(logical, entry.Name())
			// 先执行条目/路径/深度预算，再访问或下降。
			if err := w.reserve(child); err != nil {
				return err
			}

			info, err := statNoLinks(w.root, child)
			if err != nil {
				return wrapResourceError(child, err)
			}
			switch {
			case info.IsDir():
				if err := w.walkReserved(child); err != nil {
					return err
				}
			case info.Mode().IsRegular():
				if reservedResource(child, w.entry) {
					return fmt.Errorf("%w: resource %q conflicts with generated package files",
						ErrResourceConflict, child)
				}
				if err := w.collector.add(packFile{name: child, size: info.Size()}); err != nil {
					return err
				}
			default:
				return fmt.Errorf("%w: resource %q is a special file", ErrUnsafePath, child)
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return fmt.Errorf("%w: read resource directory %q: %w", ErrInvalidResource, logical, readErr)
		}
	}
}

// openDir 打开根内目录句柄。
func (w *resourceWalker) openDir(logical string) (*os.File, error) {
	local, err := localizeLogical(logical)
	if err != nil {
		return nil, fmt.Errorf("%w: %q: %w", ErrUnsafePath, logical, err)
	}

	dir, err := w.root.Open(local)
	if err != nil {
		return nil, fmt.Errorf("%w: open resource directory %q: %w", ErrInvalidResource, logical, err)
	}

	return dir, nil
}

// reserve 计入一次访问，预算由本次打包的收集器统一持有。
func (w *resourceWalker) reserve(logical string) error {
	return w.collector.reserveVisit(logical)
}

// reservedResource 判断资源是否与根清单或生成入口同名（Windows 大小写不敏感）。
func reservedResource(logical, entry string) bool {
	return strings.EqualFold(logical, manifest.Filename) || strings.EqualFold(logical, entry)
}

// wrapResourceError 把底层路径错误归入资源类别，同时保留原始错误链。
func wrapResourceError(logical string, err error) error {
	return fmt.Errorf("%w: %q: %w", ErrUnsafeResource, logical, err)
}

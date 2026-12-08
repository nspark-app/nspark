package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// compileFunc 是本次打包实际使用的编译入口。
//
// 生产路径传入 NSGo v0.5.0 的公开 bundler.Compile；测试通过内部函数显式
// 注入，不修改包级状态，也不并行共享可变编译器。
type compileFunc func(fsys fs.FS, entry string) (string, error)

// Pack 编译本地项目并发布一个新的 .nspark 包。
//
// 项目通过 os.Root 读取；收集源入口、图标与显式资源，不改写源清单或源码。
// bundle 只写进归档；若 output 位于项目内，归档及本次暂存会写入该目录。
// 编译与资源清单准备完成后，在输出父目录创建独占暂存目录，写入 Store ZIP
// 并同步关闭，再调用正式 install.Prepare 复核。只有复核与校验暂存清理都
// 完成后，才用同目录 rename 替换最终输出。
//
// 已有普通输出会被替换；替换失败时旧输出保持不变，本次暂存由调用方清理。
// 本函数不执行插件、bundle 或辅助程序，也不声称具备进程强杀或断电原子性。
func Pack(ctx context.Context, directory, output string, options PackOptions) (manifest.Manifest, error) {
	return pack(ctx, directory, output, options, bundler.Compile)
}

// pack 是 Pack 的实现，允许本次调用显式注入编译器。
func pack(
	ctx context.Context,
	directory, output string,
	options PackOptions,
	compile compileFunc,
) (_ manifest.Manifest, retErr error) {
	if compile == nil {
		return manifest.Manifest{}, fmt.Errorf("%w: nil compiler", ErrCompile)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}
	if err := validatePackPolicy(options.Policy); err != nil {
		return manifest.Manifest{}, err
	}

	projectRoot, err := cleanProjectDir(directory)
	if err != nil {
		return manifest.Manifest{}, err
	}
	outputPath, outputParent, err := cleanOutput(output)
	if err != nil {
		return manifest.Manifest{}, err
	}
	source, err := canonicalSource(options.Source)
	if err != nil {
		return manifest.Manifest{}, err
	}

	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: open project root: %w", ErrInvalidTarget, err)
	}
	rootClosed := false
	defer func() {
		if rootClosed {
			return
		}
		if closeErr := root.Close(); closeErr != nil {
			retErr = errors.Join(retErr, fmt.Errorf("%w: close project root: %w", ErrCleanup, closeErr))
		}
	}()

	manifestData, err := readManifestData(
		ctx,
		root,
		options.Policy.ManifestBytes,
		options.Policy.Limits.Entries,
		options.Policy.Limits.PathBytes,
		options.Policy.Limits.Depth,
	)
	if err != nil {
		return manifest.Manifest{}, err
	}
	m, err := manifest.Parse(manifestData)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: %w", ErrUnsupportedManifest, err)
	}
	// 旧版本配置不能伪装成使用本轮 NSGo v0.5.0 编译器。
	if m.Runtime.NSGo != SupportedNSGoVersion {
		return manifest.Manifest{}, fmtUnsupportedNSGo(m.Runtime.NSGo)
	}

	if err := requireSourceEntry(root, source); err != nil {
		return manifest.Manifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}

	// 编译器没有公开 context 参数：这里只能保证编译前、读取和编译后检查取消，
	// 不声称可以强制打断纯 CPU 编译阶段。
	compileFileSystem := newCompileFS(ctx, root)
	bundle, compileErr := compile(compileFileSystem, source)
	// 释放 bundler 可能遗留的句柄，并取出它忽略的读取、预算、取消、安全和
	// 关闭错误；正常探测缺失文件的 fs.ErrNotExist 不会变成致命错误。
	fsErr := compileFileSystem.finish()
	if compileErr != nil || fsErr != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: %w", ErrCompile, errors.Join(compileErr, fsErr))
	}
	if strings.TrimSpace(bundle) == "" {
		return manifest.Manifest{}, fmt.Errorf("%w: compiler produced an empty bundle", ErrCompile)
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}

	files, err := collectPackageFiles(
		ctx,
		root,
		m,
		manifestData,
		bundle,
		options.Resources,
		options.Policy.Limits,
	)
	if err != nil {
		return manifest.Manifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}

	staging, err := os.MkdirTemp(outputParent, "nspark-pack-")
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: create staging directory: %w", ErrInvalidOutput, err)
	}
	// 成功发布后同样删除暂存；任何提前返回都只清理本次创建的暂存目录。
	success := false
	defer func() {
		if success {
			return
		}
		if cleanupErr := removeCreatedDir(staging); cleanupErr != nil {
			retErr = errors.Join(retErr, cleanupErr)
		}
	}()

	archivePath := filepath.Join(staging, "package.nspark")
	if err := writePackageArchive(ctx, archivePath, root, files, options.Policy.Limits); err != nil {
		return manifest.Manifest{}, err
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}

	// 发布前显式关闭项目读取句柄；后续复核只读取本次暂存归档。
	closeErr := root.Close()
	rootClosed = true
	if closeErr != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: close project root: %w", ErrCleanup, closeErr)
	}

	prepared, err := install.Prepare(ctx, archivePath, outputParent, options.Policy)
	if err != nil {
		// 失败返回可能仍持有校验暂存；先按精确 owner 重试清理，不发布输出。
		if prepared != nil {
			if closeErr := prepared.Close(); closeErr != nil {
				err = errors.Join(err, fmt.Errorf("close failed verification staging: %w", closeErr))
			}
		}
		return manifest.Manifest{}, fmt.Errorf("%w: %w", ErrVerify, err)
	}
	if err := prepared.Close(); err != nil {
		return manifest.Manifest{}, fmt.Errorf("%w: close verification staging: %w", ErrVerify, err)
	}
	if err := ctx.Err(); err != nil {
		return manifest.Manifest{}, err
	}

	if err := publishArchive(ctx, archivePath, outputPath); err != nil {
		return manifest.Manifest{}, err
	}
	// 校验暂存与本次打包暂存都已释放后才报告成功。最终输出此时已经完整
	// 发布；若清理失败，必须保留并报告该副作用，不能伪称没有输出。
	if err := removeCreatedDir(staging); err != nil {
		return manifest.Manifest{}, fmt.Errorf("output %q was published but %w", outputPath, err)
	}
	success = true

	return m.Clone(), nil
}

// resolvePackPolicySchema 只构建并解析一次打包策略 schema。
var resolvePackPolicySchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return packPolicySchema().Resolve(nil)
})

// packPolicySchema 声明打包策略中的全部限额必须是正整数。
//
// 结构校验交给现有 jsonschema-go，避免手写字段正数检查；错误仍归类为
// ErrInvalidPolicy。schema 只约束本次打包使用的限额，不代表正式产品配额。
func packPolicySchema() *jsonschema.Schema {
	positiveInteger := func() *jsonschema.Schema {
		return &jsonschema.Schema{
			Type:             "integer",
			ExclusiveMinimum: jsonschema.Ptr(0.0),
		}
	}

	fields := []string{
		"ArchiveBytes",
		"DirectoryReadBytes",
		"Entries",
		"PathBytes",
		"Depth",
		"FileBytes",
		"TotalBytes",
		"CompressionRatio",
		"ManifestBytes",
	}
	properties := make(map[string]*jsonschema.Schema, len(fields))
	for _, field := range fields {
		properties[field] = positiveInteger()
	}

	return &jsonschema.Schema{
		Type:                 "object",
		Properties:           properties,
		Required:             fields,
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// validatePackPolicy 确认调用方提供了完整的正数限额，并可由 archive 校验。
func validatePackPolicy(policy install.Policy) error {
	limits := policy.Limits
	// 直接使用原始整数类型，jsonschema-go 以 big.Rat 比较，避免浮点精度问题。
	value := map[string]any{
		"ArchiveBytes":       limits.ArchiveBytes,
		"DirectoryReadBytes": limits.DirectoryReadBytes,
		"Entries":            limits.Entries,
		"PathBytes":          limits.PathBytes,
		"Depth":              limits.Depth,
		"FileBytes":          limits.FileBytes,
		"TotalBytes":         limits.TotalBytes,
		"CompressionRatio":   limits.CompressionRatio,
		"ManifestBytes":      policy.ManifestBytes,
	}

	resolved, err := resolvePackPolicySchema()
	if err != nil {
		return fmt.Errorf("%w: prepare policy schema: %w", ErrInvalidPolicy, err)
	}
	if err := resolved.Validate(value); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidPolicy, err)
	}

	return nil
}

// cleanProjectDir 校验并返回现有项目目录的绝对路径。
func cleanProjectDir(directory string) (string, error) {
	if strings.TrimSpace(directory) == "" {
		return "", fmt.Errorf("%w: project directory is empty", ErrInvalidTarget)
	}

	abs, err := filepath.Abs(filepath.Clean(directory))
	if err != nil {
		return "", fmt.Errorf("%w: %q: %w", ErrInvalidTarget, directory, err)
	}
	info, err := os.Lstat(abs)
	if err != nil {
		return "", fmt.Errorf("%w: %q: %w", ErrInvalidTarget, abs, err)
	}
	if isLinkOrReparse(info) || !info.IsDir() {
		return "", fmt.Errorf("%w: %q must be a directory, not a link or file", ErrInvalidTarget, abs)
	}
	if err := requireNoLinkComponents(abs); err != nil {
		return "", fmt.Errorf("%w: %q: %w", ErrInvalidTarget, abs, err)
	}

	return abs, nil
}

// cleanOutput 校验输出路径，返回绝对文件路径与已存在的父目录。
func cleanOutput(output string) (string, string, error) {
	if strings.TrimSpace(output) == "" {
		return "", "", fmt.Errorf("%w: output is empty", ErrInvalidOutput)
	}
	if !strings.EqualFold(filepath.Ext(output), install.Extension) {
		return "", "", fmt.Errorf("%w: %q must use %s extension", ErrInvalidOutput, output, install.Extension)
	}

	abs, err := filepath.Abs(filepath.Clean(output))
	if err != nil {
		return "", "", fmt.Errorf("%w: %q: %w", ErrInvalidOutput, output, err)
	}
	parent := filepath.Dir(abs)
	if err := requireExistingDir(parent); err != nil {
		return "", "", fmt.Errorf("%w: %w", ErrInvalidOutput, err)
	}
	if err := requireNoLinkComponents(parent); err != nil {
		return "", "", fmt.Errorf("%w: parent %q: %w", ErrInvalidOutput, parent, err)
	}
	if info, err := os.Lstat(abs); err == nil {
		if isLinkOrReparse(info) || !info.Mode().IsRegular() {
			return "", "", fmt.Errorf("%w: %q exists and is not a regular file", ErrInvalidOutput, abs)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", "", fmt.Errorf("%w: stat %q: %w", ErrInvalidOutput, abs, err)
	}

	return abs, parent, nil
}

// dirReadBatch 是一次目录读取的最大条目数，避免按整个目录大小分配。
const dirReadBatch = 64

// findRootManifest 在根目录按批查找精确名称的根清单，并限制访问条目数。
//
// 读取按固定批次进行，边界在继续分配或读取之前生效；不递归根目录。
func findRootManifest(
	ctx context.Context,
	root *os.Root,
	entriesLimit, pathBytes, depth int,
) (retErr error) {
	if entriesLimit <= 0 {
		return fmt.Errorf("%w: root entries limit must be positive", ErrLimitExceeded)
	}
	// 根清单是固定单层路径，同样受调用方路径与深度预算约束。
	if len(manifest.Filename) > pathBytes {
		return fmt.Errorf("%w: path %q is %d bytes, limit %d",
			ErrLimitExceeded, manifest.Filename, len(manifest.Filename), pathBytes)
	}
	if depth < 1 {
		return fmt.Errorf("%w: root manifest depth 1 exceeds limit %d", ErrLimitExceeded, depth)
	}

	dir, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("%w: read project root: %w", ErrUnsupportedManifest, err)
	}
	defer func() {
		if closeErr := dir.Close(); closeErr != nil {
			retErr = errors.Join(retErr,
				fmt.Errorf("%w: close project root: %w", ErrUnsupportedManifest, closeErr))
		}
	}()

	visited := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		batch, readErr := dir.ReadDir(dirReadBatch)
		for _, entry := range batch {
			visited++
			if visited > entriesLimit {
				return fmt.Errorf("%w: project root has more than %d entries",
					ErrLimitExceeded, entriesLimit)
			}
			if entry.Name() == manifest.Filename {
				return nil
			}
		}
		if errors.Is(readErr, io.EOF) {
			return fmt.Errorf("%w: missing root %s", ErrUnsupportedManifest, manifest.Filename)
		}
		if readErr != nil {
			return fmt.Errorf("%w: read project root: %w", ErrUnsupportedManifest, readErr)
		}
	}
}

// readManifestData 精确读取根 manifest.json，并限制实际读取字节数。
func readManifestData(
	ctx context.Context,
	root *os.Root,
	limit int64,
	entriesLimit, pathBytes, depth int,
) ([]byte, error) {
	if err := findRootManifest(ctx, root, entriesLimit, pathBytes, depth); err != nil {
		return nil, err
	}

	info, err := statNoLinks(root, manifest.Filename)
	if err != nil {
		return nil, wrapManifestError(err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrUnsupportedManifest, manifest.Filename)
	}
	if info.Size() < 0 || info.Size() > limit {
		return nil, fmt.Errorf("%w: manifest declares %d bytes, limit %d",
			ErrLimitExceeded, info.Size(), limit)
	}

	file, opened, err := openNoLinks(root, manifest.Filename)
	if err != nil {
		return nil, wrapManifestError(err)
	}
	if err := ctx.Err(); err != nil {
		return nil, errors.Join(err, file.Close())
	}

	data, readErr := io.ReadAll(io.LimitReader(file, limit+1))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if opened.Size() != int64(len(data)) {
		return nil, fmt.Errorf("%w: manifest changed while reading", ErrUnsupportedManifest)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: manifest exceeds %d bytes", ErrLimitExceeded, limit)
	}

	return data, nil
}

// wrapManifestError 把清单路径错误归入清单类别，同时保留原始错误链。
func wrapManifestError(err error) error {
	return fmt.Errorf("%w: %w", ErrUnsupportedManifest, err)
}

// requireSourceEntry 确认源入口存在且是普通文件。
func requireSourceEntry(root *os.Root, source string) error {
	info, err := statNoLinks(root, source)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: source %q is missing: %w", ErrInvalidSource, source, err)
		}

		return fmt.Errorf("%w: source %q: %w", ErrInvalidSource, source, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%w: source %q is not a regular file", ErrInvalidSource, source)
	}

	return nil
}

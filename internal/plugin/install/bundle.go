package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// maxBundleReadBytes 沿用安装策略的单文件工程上界（128 MiB）。
// 它只限制一次只读加载的内存输入，不是插件包、用户数据或运行时的最终配额。
const maxBundleReadBytes = 128 << 20

var (
	// ErrInvalidBundlePolicy 表示只读策略没有给出有效的显式字节上限。
	ErrInvalidBundlePolicy = errors.New("install: invalid bundle read policy")
	// ErrPluginNotInstalled 表示插件不在当前 Store 的已提交目录快照中。
	ErrPluginNotInstalled = errors.New("install: plugin is not installed")
	// ErrPluginDisabled 表示快照或磁盘记录中的插件尚未启用。
	ErrPluginDisabled = errors.New("install: plugin is disabled")
	// ErrBundleTooLarge 表示入口文件超过调用方给出的只读字节上限。
	ErrBundleTooLarge = errors.New("install: bundle exceeds byte limit")
)

// BundlePolicy 是一次已安装入口读取的显式策略；本包不提供默认策略。
// Host 仅用于兼容性复核，支持能力和 Enabled 都不代表用户授权。
type BundlePolicy struct {
	// ManifestBytes 必须为正数，且不超过 Store 的元数据工程上界（1 MiB）。
	ManifestBytes int64
	// BundleBytes 必须为正数，且不超过本模块的单文件工程上界（128 MiB）。
	BundleBytes int64
	// Host 是调用方声明的真实宿主兼容性信息。
	Host manifest.Host
}

// Bundle 是绑定固定已提交版本的只读内容，不持有文件句柄或运行时资源。
// Record 为独立深复制；Source 只保证非空且 UTF-8 有效，不保证 JS 可解析、
// 代码可信或可以安全执行。运行适配器仍须建立会话身份和显式权限边界。
type Bundle struct {
	Record catalog.Record
	Source string
	Root   string
}

// CandidateBundle 是一次成功准备、尚未提交候选包的只读入口快照。
// 它不包含已安装记录或文件系统路径，不能替代 Bundle 进入普通插件加载流程。
type CandidateBundle struct {
	Manifest manifest.Manifest
	Source   string
}

// ReadCandidateBundle 只读取 Prepared 独占的暂存包，不执行其中内容。
//
// 每次调用都会重读并复核暂存清单、入口、图标和辅助程序资源；暂存根通过
// os.Root 固定在 Prepared 创建的直属目录内。关闭、已提交或清理失败的
// Prepared 不可读取。返回值不暴露路径，也不伪造已安装的 catalog.Record。
func (p *Prepared) ReadCandidateBundle(ctx context.Context, policy BundlePolicy) (CandidateBundle, error) {
	if p == nil {
		return CandidateBundle{}, ErrPreparedClosed
	}
	if ctx == nil {
		ctx = context.TODO()
	}
	if err := ctx.Err(); err != nil {
		return CandidateBundle{}, err
	}
	if err := validateBundlePolicy(policy); err != nil {
		return CandidateBundle{}, err
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.state != preparedNew || p.dir == "" || p.parent == "" {
		return CandidateBundle{}, ErrPreparedClosed
	}
	if err := checkBundleRoot(ctx, p.parent); err != nil {
		return CandidateBundle{}, err
	}
	relative, err := filepath.Rel(p.parent, p.dir)
	if err != nil || relative == "." || filepath.IsAbs(relative) ||
		strings.ContainsAny(relative, `/\\`) || !strings.HasPrefix(relative, stagingPattern) {
		return CandidateBundle{}, fmt.Errorf("%w: prepared directory is not an owned staging child", ErrPreparedClosed)
	}

	parentRoot, err := os.OpenRoot(p.parent)
	if err != nil {
		return CandidateBundle{}, fmt.Errorf("install: open candidate staging parent: %w", err)
	}
	defer parentRoot.Close()

	info, err := parentRoot.Lstat(relative)
	if err != nil {
		return CandidateBundle{}, fmt.Errorf("install: inspect candidate staging directory: %w", err)
	}
	if !info.IsDir() || iconPathUnsafe(info) {
		return CandidateBundle{}, ErrUnsafeMetadata
	}
	root, err := parentRoot.OpenRoot(relative)
	if err != nil {
		return CandidateBundle{}, fmt.Errorf("install: open candidate staging directory: %w", err)
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil {
		return CandidateBundle{}, fmt.Errorf("install: stat candidate staging handle: %w", err)
	}
	if !opened.IsDir() || iconPathUnsafe(opened) {
		return CandidateBundle{}, ErrUnsafeMetadata
	}

	data, err := readBundleFile(ctx, root, manifest.Filename, policy.ManifestBytes,
		ErrMissingManifest, manifest.ErrInvalidManifest, ErrManifestTooLarge)
	if err != nil {
		return CandidateBundle{}, err
	}
	parsed, err := manifest.Parse(data)
	if err != nil {
		return CandidateBundle{}, err
	}
	if !reflect.DeepEqual(parsed, p.value) {
		return CandidateBundle{}, ErrManifestMismatch
	}
	if err := manifest.CheckCompatibility(parsed, policy.Host); err != nil {
		return CandidateBundle{}, err
	}
	if parsed.Icon != "" {
		file, _, err := openBundleFile(root, parsed.Icon, ErrMissingIcon, ErrMissingIcon)
		if err != nil {
			return CandidateBundle{}, err
		}
		if err := file.Close(); err != nil {
			return CandidateBundle{}, fmt.Errorf("install: close candidate icon: %w", err)
		}
	}
	for _, process := range parsed.Processes {
		if err := verifyProcess(root, process); err != nil {
			return CandidateBundle{}, err
		}
	}
	source, err := readBundleFile(ctx, root, parsed.Entry, policy.BundleBytes,
		ErrMissingEntry, ErrInvalidEntry, ErrBundleTooLarge)
	if err != nil {
		return CandidateBundle{}, err
	}
	if !utf8.Valid(source) {
		return CandidateBundle{}, fmt.Errorf("%w: bundle is not valid utf-8", ErrInvalidEntry)
	}
	if err := ctx.Err(); err != nil {
		return CandidateBundle{}, err
	}

	return CandidateBundle{Manifest: parsed.Clone(), Source: string(source)}, nil
}

// ReadBundle 从当前 Store 读取调用方明确选定的已启用版本，不执行任何内容。
//
// 调用与提交、恢复、关闭共用既有串行令牌；待恢复状态直接拒绝，不隐式恢复。
// 读取前后都比较完整 current 与目录快照，版本改变时拒绝而不偷偷读取新版本。
// 文件路径逐段拒绝链接、重解析点和特殊文件，并用 os.Root 保持根约束。
// 这些检查不消除同一用户的 TOCTOU、硬链接或原地内容篡改，也不是 OS 沙箱。
// 所有本次打开的句柄均在返回前关闭；任一错误都返回零值 Bundle。
func (s *Store) ReadBundle(ctx context.Context, id, expectedTransactionID string, policy BundlePolicy) (Bundle, error) {
	return s.readBundle(ctx, id, expectedTransactionID, policy, readBundleFile)
}

// readBundle 只在文件读取边界接受替代实现，供确定性故障回归使用。
// 生产入口固定传入真实读取函数，不公开钩子、不创建后台任务。
func (s *Store) readBundle(ctx context.Context, id, expectedTransactionID string, policy BundlePolicy,
	readFile func(context.Context, *os.Root, string, int64, error, error, error) ([]byte, error)) (Bundle, error) {
	if s == nil || s.opsLock == nil || s.catalog == nil {
		return Bundle{}, ErrStoreClosed
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return Bundle{}, err
	}
	if err := validateBundlePolicy(policy); err != nil {
		return Bundle{}, err
	}

	var bundle Bundle
	err := s.withInstalledVersion(ctx, id, expectedTransactionID, installedVersionPolicy{
		manifestBytes: policy.ManifestBytes,
		host:          policy.Host,
	}, func(versionRoot *os.Root, record catalog.Record) error {
		data, err := readFile(ctx, versionRoot, record.Manifest.Entry, policy.BundleBytes,
			ErrMissingEntry, ErrInvalidEntry, ErrBundleTooLarge)
		if err != nil {
			return err
		}
		if !utf8.Valid(data) {
			return fmt.Errorf("%w: bundle is not valid utf-8", ErrInvalidEntry)
		}
		bundle = Bundle{
			Record: record.Clone(), Source: string(data),
			Root: filepath.Join(s.rootPath, filepath.FromSlash(record.Directory)),
		}

		return nil
	})
	if err != nil {
		return Bundle{}, err
	}

	return bundle, nil
}

// installedVersionPolicy 只传递已由各读取入口校验的清单限额与兼容性信息。
type installedVersionPolicy struct {
	manifestBytes int64
	host          manifest.Host
}

// withInstalledVersion 在串行令牌内复核固定已安装版本，并负责关闭版本根。
// 回调仅在本次调用期间借用句柄；前后 current 复核和关闭全部成功后才能返回内容。
func (s *Store) withInstalledVersion(ctx context.Context, id, expectedTransactionID string,
	policy installedVersionPolicy, read func(*os.Root, catalog.Record) error) error {
	release, err := s.acquire(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.checkWritable(); err != nil {
		return err
	}
	if s.root == nil {
		return ErrStoreClosed
	}
	if expectedTransactionID == "" {
		return ErrTransactionConflict
	}

	// ID 与目录只从已校验的 Catalog 取出，不把任意调用方路径交给文件系统。
	record, ok := s.Lookup(id)
	if !ok {
		return ErrPluginNotInstalled
	}
	if record.TransactionID != expectedTransactionID {
		return ErrTransactionConflict
	}
	if !record.Enabled {
		return ErrPluginDisabled
	}
	if err := checkBundleRoot(ctx, s.rootPath); err != nil {
		return err
	}
	if err := s.checkBundleCurrent(ctx, record); err != nil {
		return err
	}

	if err := s.inspectInstalledVersion(ctx, record, policy, read); err != nil {
		return err
	}
	if err := s.checkBundleCurrent(ctx, record); err != nil {
		return err
	}

	return ctx.Err()
}

// inspectInstalledVersion 只复核固定版本，不取得串行令牌，也不判断 Enabled。
// 调用方必须持有 Store 令牌并在需要的边界核对 current；启用前复核和读取共用此路径。
func (s *Store) inspectInstalledVersion(ctx context.Context, record catalog.Record,
	policy installedVersionPolicy, inspect func(*os.Root, catalog.Record) error) (retErr error) {
	expectedDirectory, err := catalog.VersionDirectory(record.Manifest.ID, record.Manifest.Version, record.TransactionID)
	if err != nil {
		return err
	}
	if record.Directory != expectedDirectory {
		return ErrInvalidMetadata
	}
	if err := checkBundleDirectories(ctx, s.root, record.Directory); err != nil {
		return err
	}
	local, err := localizeLogical(record.Directory)
	if err != nil {
		return err
	}
	versionRoot, err := s.root.OpenRoot(local)
	if err != nil {
		return fmt.Errorf("install: open bundle version: %w", err)
	}
	defer func() {
		if err := versionRoot.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("install: close bundle version: %w", err))
		}
	}()
	openedRoot, err := versionRoot.Stat(".")
	if err != nil {
		return fmt.Errorf("install: stat bundle version handle: %w", err)
	}
	if !openedRoot.IsDir() || iconPathUnsafe(openedRoot) {
		return ErrUnsafeMetadata
	}

	data, err := readBundleFile(ctx, versionRoot, manifest.Filename, policy.manifestBytes,
		ErrMissingManifest, manifest.ErrInvalidManifest, ErrManifestTooLarge)
	if err != nil {
		return err
	}
	parsed, err := manifest.Parse(data)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(parsed, record.Manifest) {
		return ErrManifestMismatch
	}
	if err := manifest.CheckCompatibility(parsed, policy.host); err != nil {
		return err
	}
	if parsed.Icon != "" {
		// 图标只复核静态资源与实际句柄，不解码、不读取外部 URL。
		file, _, err := openBundleFile(versionRoot, parsed.Icon, ErrMissingIcon, ErrMissingIcon)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return fmt.Errorf("install: close bundle icon: %w", err)
		}
	}
	for _, process := range parsed.Processes {
		if err := verifyProcess(versionRoot, process); err != nil {
			return err
		}
	}
	if err := inspect(versionRoot, record); err != nil {
		return err
	}

	return ctx.Err()
}

// resolveBundlePolicySchema 只构建并解析一次只读策略 schema。
var resolveBundlePolicySchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	return bundlePolicySchema().Resolve(nil)
})

// bundlePolicySchema 声明正数和上界，同时保证额外一字节不会溢出。
func bundlePolicySchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object",
		Properties: map[string]*jsonschema.Schema{
			"ManifestBytes": {
				Type: "integer", Minimum: jsonschema.Ptr(1.0),
				Maximum: jsonschema.Ptr(float64(maxMetadataFileBytes)),
			},
			"BundleBytes": {
				Type: "integer", Minimum: jsonschema.Ptr(1.0),
				Maximum: jsonschema.Ptr(float64(maxBundleReadBytes)),
			},
		},
		Required:             []string{"ManifestBytes", "BundleBytes"},
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

// validateBundlePolicy 使用既有校验库检查结构体的限额，不手写字段判断。
func validateBundlePolicy(policy BundlePolicy) error {
	resolved, err := resolveBundlePolicySchema()
	if err != nil {
		return fmt.Errorf("%w: resolve schema: %w", ErrInvalidBundlePolicy, err)
	}
	if err := resolved.Validate(map[string]any{
		"ManifestBytes": policy.ManifestBytes,
		"BundleBytes":   policy.BundleBytes,
	}); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidBundlePolicy, err)
	}

	return nil
}

// checkBundleRoot 检查安装根及其祖先；只检查属性，不创建或修复目录。
func checkBundleRoot(ctx context.Context, rootPath string) error {
	if rootPath == "" || !filepath.IsAbs(rootPath) {
		return ErrInvalidRoot
	}
	for current := filepath.Clean(rootPath); ; current = filepath.Dir(current) {
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := os.Lstat(current)
		if err != nil {
			return fmt.Errorf("install: inspect bundle root ancestor: %w", err)
		}
		if !info.IsDir() || iconPathUnsafe(info) {
			return fmt.Errorf("%w: bundle root ancestor is not a real directory", ErrUnsafeMetadata)
		}
		if filepath.Dir(current) == current {
			return nil
		}
	}
}

// checkBundleCurrent 有界读取完整记录，拒绝禁用、身份变更或目录快照不一致。
func (s *Store) checkBundleCurrent(ctx context.Context, expected catalog.Record) error {
	data, err := readBundleFile(ctx, s.root, expected.Manifest.ID+"/"+currentFilename,
		maxMetadataFileBytes, ErrInvalidMetadata, ErrInvalidMetadata, ErrMetadataLimit)
	if err != nil {
		return err
	}
	current, err := catalog.Parse(data)
	if err != nil {
		return err
	}
	if !current.Enabled {
		return ErrPluginDisabled
	}
	if !reflect.DeepEqual(current, expected) {
		return ErrTransactionConflict
	}

	return nil
}

// checkBundleDirectories 逐段检查版本路径，避免只检查最终目录而漏过 junction。
func checkBundleDirectories(ctx context.Context, root *os.Root, logical string) error {
	local, err := localizeLogical(logical)
	if err != nil {
		return err
	}
	accumulated := ""
	for part := range strings.SplitSeq(local, string(filepath.Separator)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		accumulated = filepath.Join(accumulated, part)
		info, err := root.Lstat(accumulated)
		if err != nil {
			return fmt.Errorf("install: inspect bundle directory %q: %w", logical, err)
		}
		if !info.IsDir() || iconPathUnsafe(info) {
			return fmt.Errorf("%w: bundle directory %q is not a real directory", ErrUnsafeMetadata, logical)
		}
	}

	return nil
}

// openBundleFile 复用图标路径的逐段检查，再复核实际打开的普通文件句柄。
// 调用成功后文件由调用方关闭；失败时不转移句柄所有权。
func openBundleFile(root *os.Root, logical string, missing, invalid error) (_ *os.File, _ os.FileInfo, retErr error) {
	local, err := localizeResource(logical)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %q: %w", invalid, logical, err)
	}
	if _, err := statIconSegments(root, local); err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil, fmt.Errorf("%w: %q: %w", missing, logical, err)
		case errors.Is(err, errIconUnsafe):
			return nil, nil, fmt.Errorf("%w: %q: %w", invalid, logical, errors.Join(ErrUnsafeMetadata, err))
		default:
			return nil, nil, fmt.Errorf("install: inspect bundle file %q: %w", logical, err)
		}
	}
	file, err := root.Open(local)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil, fmt.Errorf("%w: %q: %w", missing, logical, err)
		}
		return nil, nil, fmt.Errorf("install: open bundle file %q: %w", logical, err)
	}
	defer func() {
		if retErr != nil {
			retErr = errors.Join(retErr, file.Close())
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, fmt.Errorf("install: stat bundle file %q: %w", logical, err)
	}
	if !info.Mode().IsRegular() || iconPathUnsafe(info) {
		return nil, nil, fmt.Errorf("%w: %q: %w", invalid, logical, ErrUnsafeMetadata)
	}

	return file, info, nil
}

// readBundleFile 保留入口和元数据的非空语义，读取边界签名保持不变。
func readBundleFile(ctx context.Context, root *os.Root, logical string, limit int64,
	missing, invalid, tooLarge error) ([]byte, error) {
	return readVersionFile(ctx, root, logical, limit, missing, invalid, tooLarge, false)
}

// readVersionFile 同时限制句柄声明大小和实际读取量，不把截断内容交给上层。
// allowEmpty 只放宽空普通文件；大小改变、取消与关闭错误仍保留，失败不返回字节。
func readVersionFile(ctx context.Context, root *os.Root, logical string, limit int64,
	missing, invalid, tooLarge error, allowEmpty bool) (data []byte, retErr error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	file, info, err := openBundleFile(root, logical, missing, invalid)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := file.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("install: close bundle file %q: %w", logical, err))
		}
		if retErr != nil {
			data = nil
		}
	}()
	if info.Size() < 0 || (!allowEmpty && info.Size() == 0) {
		return nil, fmt.Errorf("%w: %q is empty", invalid, logical)
	}
	if info.Size() > limit {
		return nil, fmt.Errorf("%w: %q exceeds %d bytes", tooLarge, logical, limit)
	}
	data, err = io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, fmt.Errorf("install: read bundle file %q: %w", logical, err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %q exceeds %d bytes", tooLarge, logical, limit)
	}
	if int64(len(data)) != info.Size() {
		return nil, fmt.Errorf("%w: %q changed size during read", invalid, logical)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	return data, nil
}

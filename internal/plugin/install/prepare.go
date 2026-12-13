// Package install 完成 .nspp 插件包在执行前的安装准备。
//
// Prepare 只读取同一只读文件句柄，复用 archive 的 ZIP 预检与安全解包，
// 把内容写入调用方自有暂存父目录下的唯一子目录，再解析并校验清单、入口与
// 图标，返回可供安装界面展示的预览。它不执行包内代码、不渲染图像资源、
// 不授予能力，也不提交版本或修改插件注册、旧版本和用户数据。
package install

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

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// Extension 是 NSpark 插件包要求的扩展名。
const Extension = ".nspp"

// stagingPattern 是暂存子目录的命名前缀；os.MkdirTemp 会追加随机后缀。
const stagingPattern = "nspark-install-"

// Policy 是一次安装准备所需的全部外部输入。
//
// 所有资源限额、版本要求和宿主能力都由调用方显式提供；本包不内置默认值，
// 兼容性匹配成功也不代表用户已授权清单声明的能力。
type Policy struct {
	// Limits 约束归档读取、条目检查与解包资源。
	Limits archive.Limits
	// ManifestBytes 是根 manifest.json 允许的字节数，独立于归档限额。
	ManifestBytes int64
	// Host 是调用方声明的当前宿主 API、NSGo 版本与支持能力。
	Host manifest.Host
	// Source 是安装包的实际来源；为空时由 Store.Prepare 按本地包处理。
	// 市场安装应传入官方或第三方仓库，不能从包内清单推断来源。
	Source catalog.Source
}

// Stage 标识安装准备失败发生的阶段，便于调用方分类展示。
type Stage string

const (
	// StageInput 表示文件打开、扩展名、普通文件或暂存父目录等输入检查。
	StageInput Stage = "input"
	// StageArchive 表示 ZIP 预检、根清单定位或清单声明大小检查。
	StageArchive Stage = "archive"
	// StageStaging 表示创建暂存子目录或打开暂存根失败。
	StageStaging Stage = "staging"
	// StageExtract 表示安全解包或读取解出的清单文件失败。
	StageExtract Stage = "extract"
	// StageManifest 表示清单读取、解析或语义校验失败。
	StageManifest Stage = "manifest"
	// StageValidation 表示入口或图标资源检查失败。
	StageValidation Stage = "validation"
	// StageCompatibility 表示宿主 API、NSGo 或能力兼容性检查失败。
	StageCompatibility Stage = "compatibility"
	// StageCleanup 表示暂存子目录清理失败。
	StageCleanup Stage = "cleanup"
)

var (
	// ErrInvalidPolicy 表示调用方提供的 Policy 缺少正数限额。
	ErrInvalidPolicy = errors.New("install: invalid policy")
	// ErrInvalidStagingParent 表示暂存父目录不是绝对目录。
	ErrInvalidStagingParent = errors.New("install: invalid staging parent")
	// ErrInvalidExtension 表示包文件不使用 .nspp 扩展名。
	ErrInvalidExtension = errors.New("install: package must use .nspp extension")
	// ErrNotRegularFile 表示包路径不是普通文件。
	ErrNotRegularFile = errors.New("install: package is not a regular file")
	// ErrMissingManifest 表示包根缺少精确的 manifest.json。
	ErrMissingManifest = errors.New("install: package is missing root manifest.json")
	// ErrManifestTooLarge 表示清单超过调用方声明的字节上限。
	ErrManifestTooLarge = errors.New("install: manifest exceeds byte limit")
	// ErrMissingEntry 表示清单声明的入口文件不存在。
	ErrMissingEntry = errors.New("install: plugin entry file is missing")
	// ErrInvalidEntry 表示入口不是普通非空文件。
	ErrInvalidEntry = errors.New("install: plugin entry is not a non-empty regular file")
	// ErrMissingIcon 表示清单声明的图标不存在或不是普通文件。
	ErrMissingIcon = errors.New("install: plugin icon is missing or not a regular file")
	// ErrInvalidProcess 表示清单登记的辅助程序或工作目录不存在或不安全。
	ErrInvalidProcess = errors.New("install: declared process is invalid")
	// ErrCleanup 表示删除暂存子目录失败或拒绝删除非本事务目录。
	ErrCleanup = errors.New("install: staging cleanup failed")
)

// Error 是带阶段的安装准备错误。
//
// Err 保留底层错误，调用方可用 errors.Is 判断 archive、manifest、context
// 等哨兵，也可用 errors.As 取出 *archive.EntryError、*manifest.ParseError
// 或本类型；Stage 说明失败发生在哪一阶段。
type Error struct {
	Stage Stage
	Err   error
}

// Error 实现 error 接口。
func (e *Error) Error() string {
	if e == nil {
		return "install: <nil error>"
	}
	if e.Err == nil {
		return "install " + string(e.Stage)
	}

	return "install " + string(e.Stage) + ": " + e.Err.Error()
}

// Unwrap 返回底层错误，供 errors.Is/As 继续判断。
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}

	return e.Err
}

// Prepared 持有一次准备的独占暂存资源，成功时才提供清单预览。
//
// 它不表示插件已安装、已授权或可执行；调用方仍需完成来源展示、用户确认和
// 版本提交。失败且清理未完成时只保留 Close 重试所有权，不可提交。即使同时
// 返回错误，非 nil Prepared 也必须调用 Close 回收；类型包含互斥锁，不应复制。
type Prepared struct {
	mu     sync.Mutex
	parent string
	dir    string
	value  manifest.Manifest

	// 以下字段只由 Store 管理：owner 标识暂存目录所属的写入 Store，
	// staging 是安装根内的逻辑暂存路径，source 是安装来源。
	owner   *Store
	staging string
	source  catalog.Source

	// state、result 与 commitErr 记录提交所有权状态；Close 与 Commit 都通过
	// mu 串行。重复提交已成功的 Prepared 返回原结果与原错误。
	state     preparedState
	result    CommitResult
	commitErr error
}

// Directory 返回本次准备的暂存子目录。
//
// 仅在 Prepare 成功时该目录内容才已通过全部检查；失败返回的目录只用于
// 精确清理，不可执行或提交。Close 成功后返回空字符串。
func (p *Prepared) Directory() string {
	if p == nil {
		return ""
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.dir
}

// Manifest 返回清单预览的深复制。
//
// 调用方可以修改返回值的切片而不影响 Prepared 内部状态；Close 之后仍可
// 读取成功准备的预览元数据。准备失败的 cleanup-only owner 返回零值。
func (p *Prepared) Manifest() manifest.Manifest {
	if p == nil {
		return manifest.Manifest{}
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	return p.value.Clone()
}

// Close 幂等删除本次准备独占的暂存子目录。
//
// 成功删除后重复调用返回 nil。删除失败时保留目录和状态，返回包装 ErrCleanup
// 的 *Error，调用方可以重试；不会删除暂存父目录或其他现有内容。
//
// 一旦提交已经把暂存目录转移为版本目录，Close 不再拥有该目录，也不会删除
// 已发布或待恢复的版本；此时 Close 是幂等的无操作。
func (p *Prepared) Close() error {
	if p == nil {
		return nil
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	// 未转移的成功准备和失败 cleanup-only owner 都持有可删除的独占暂存。
	if p.state != preparedNew && p.state != preparedCleanupOnly {
		p.dir = ""

		return nil
	}
	if p.dir == "" {
		p.state = preparedClosed

		return nil
	}
	if err := removeStagingDir(p.dir, p.parent); err != nil {
		return err
	}
	p.dir = ""
	p.staging = ""
	p.state = preparedClosed

	return nil
}

// Prepare 检查 .nspp 包并解包到调用方的暂存父目录。
//
// filename 必须是以 .nspp 结尾（Windows 大小写不敏感）的普通文件；
// stagingParent 必须是已存在的绝对目录。整个流程只使用打开后的一只只读文件
// 句柄完成普通文件检查、ZIP 预检和解包，避免检查与实际读取不同源。
//
// 成功后返回的 Prepared 持有唯一暂存子目录；失败或取消只清理该子目录，
// 不影响父目录中的已有文件。删除失败时同时返回不可提交的非 nil Prepared
// 与错误，调用方必须保留 owner 供 Close 重试。Prepare 不执行 bundle、辅助
// 程序或资源解码，也不提供直接运行未完全验证内容的 API。
func Prepare(ctx context.Context, filename, stagingParent string, policy Policy) (prepared *Prepared, retErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := validatePolicy(policy); err != nil {
		return nil, err
	}
	if err := checkContext(ctx, StageInput); err != nil {
		return nil, err
	}

	// 扩展名只用于识别安装入口，不代表包内容合法；先于打开文件拒绝错误入口。
	if !strings.EqualFold(filepath.Ext(filename), Extension) {
		return nil, stageError(StageInput, fmt.Errorf("%w: %q", ErrInvalidExtension, filepath.Base(filename)))
	}

	// 同一只读句柄贯穿普通文件检查、ZIP 预检和解包。
	source, err := os.Open(filename)
	if err != nil {
		return nil, stageError(StageInput, fmt.Errorf("open package: %w", err))
	}
	sourceClosed := false
	defer func() {
		if sourceClosed {
			return
		}
		if closeErr := source.Close(); closeErr != nil {
			retErr = errors.Join(retErr, stageError(StageInput, fmt.Errorf("close package: %w", closeErr)))
		}
	}()

	info, err := source.Stat()
	if err != nil {
		return nil, stageError(StageInput, fmt.Errorf("stat package: %w", err))
	}
	if !info.Mode().IsRegular() {
		return nil, stageError(StageInput, fmt.Errorf("%w: %q", ErrNotRegularFile, filepath.Base(filename)))
	}

	archiveFile, err := archive.Open(ctx, source, info.Size(), policy.Limits)
	if err != nil {
		return nil, stageError(StageArchive, err)
	}

	// FileSize 区分大小写，且只为文件条目建立索引；因此这里同时验证
	// manifest.json 位于包根、名称精确且不是目录。
	manifestSize, ok := archiveFile.FileSize(manifest.Filename)
	if !ok {
		return nil, stageError(StageArchive, fmt.Errorf("%w: %q", ErrMissingManifest, manifest.Filename))
	}
	if manifestSize > uint64(policy.ManifestBytes) {
		return nil, stageError(StageArchive,
			fmt.Errorf("%w: declares %d bytes, limit %d", ErrManifestTooLarge, manifestSize, policy.ManifestBytes))
	}

	parent, err := validateStagingParent(stagingParent)
	if err != nil {
		return nil, err
	}
	if err := checkContext(ctx, StageStaging); err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp(parent, stagingPattern)
	if err != nil {
		return nil, stageError(StageStaging, fmt.Errorf("create staging directory: %w", err))
	}

	// 从创建目录起就建立 owner；只有全部检查与句柄关闭成功后才允许提交。
	owner := &Prepared{parent: parent, dir: dir, state: preparedCleanupOnly}
	var root *os.Root
	rootClosed := false
	success := false
	defer func() {
		if success {
			return
		}
		if root != nil && !rootClosed {
			closeErr := root.Close()
			rootClosed = true
			if closeErr != nil {
				retErr = errors.Join(retErr, stageError(StageStaging, fmt.Errorf("close staging root: %w", closeErr)))
			}
		}
		if cleanupErr := owner.Close(); cleanupErr != nil {
			// return nil, err 不能丢掉清理失败的资源；命名返回值交回原 owner。
			prepared = owner
			retErr = errors.Join(retErr, cleanupErr)
		}
	}()

	root, err = os.OpenRoot(dir)
	if err != nil {
		return nil, stageError(StageStaging, fmt.Errorf("open staging root: %w", err))
	}

	if err := archiveFile.Extract(ctx, root); err != nil {
		return nil, stageError(StageExtract, err)
	}
	if err := checkContext(ctx, StageExtract); err != nil {
		return nil, err
	}

	// 清单从实际解出的文件读取，保证预览与最终暂存内容同源。
	data, err := readManifestFile(root, manifestSize, policy.ManifestBytes)
	if err != nil {
		return nil, err
	}
	if err := checkContext(ctx, StageManifest); err != nil {
		return nil, err
	}

	parsed, err := manifest.Parse(data)
	if err != nil {
		return nil, stageError(StageManifest, err)
	}
	if err := checkContext(ctx, StageManifest); err != nil {
		return nil, err
	}

	// 先用归档逻辑索引确认声明名称与 ZIP 成员精确一致，再用暂存根检查
	// 实际文件类型和大小；root.Stat 的 Windows 大小写行为不会放宽包内名称。
	entryKind, ok := archiveFile.EntryKind(parsed.Entry)
	if !ok {
		return nil, stageError(StageValidation, fmt.Errorf("%w: %q", ErrMissingEntry, parsed.Entry))
	}
	if entryKind != archive.EntryFile {
		return nil, stageError(StageValidation, fmt.Errorf("%w: %q", ErrInvalidEntry, parsed.Entry))
	}
	if parsed.Icon != "" {
		iconKind, ok := archiveFile.EntryKind(parsed.Icon)
		if !ok || iconKind != archive.EntryFile {
			return nil, stageError(StageValidation, fmt.Errorf("%w: %q", ErrMissingIcon, parsed.Icon))
		}
	}
	if err := verifyEntry(root, parsed.Entry); err != nil {
		return nil, err
	}
	if err := verifyIcon(root, parsed.Icon); err != nil {
		return nil, err
	}
	for _, process := range parsed.Processes {
		if err := verifyProcess(root, process); err != nil {
			return nil, stageError(StageValidation, err)
		}
	}
	if err := checkContext(ctx, StageValidation); err != nil {
		return nil, err
	}

	if err := manifest.CheckCompatibility(parsed, policy.Host); err != nil {
		return nil, stageError(StageCompatibility, err)
	}

	rootCloseErr := root.Close()
	rootClosed = true
	if rootCloseErr != nil {
		return nil, stageError(StageStaging, fmt.Errorf("close staging root: %w", rootCloseErr))
	}
	sourceCloseErr := source.Close()
	sourceClosed = true
	if sourceCloseErr != nil {
		return nil, stageError(StageInput, fmt.Errorf("close package: %w", sourceCloseErr))
	}
	owner.value = parsed
	owner.state = preparedNew
	success = true

	return owner, nil
}

// validatePolicy 检查调用方必须显式提供的清单字节上限。
func validatePolicy(policy Policy) error {
	if policy.ManifestBytes <= 0 {
		return stageError(StageInput, fmt.Errorf("%w: ManifestBytes must be positive", ErrInvalidPolicy))
	}

	return nil
}

// validateStagingParent 确认暂存父目录是已存在的绝对普通目录。
//
// 拒绝符号链接形式，避免清理路径与调用方声明的归属不一致；不解析更上层
// 的符号链接，调用方应传入自己信任的宿主目录。
func validateStagingParent(dir string) (string, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return "", stageError(StageInput,
			fmt.Errorf("%w: %q must be an absolute path", ErrInvalidStagingParent, dir))
	}

	clean := filepath.Clean(dir)
	info, err := os.Lstat(clean)
	if err != nil {
		return "", stageError(StageInput, fmt.Errorf("%w: %q: %w", ErrInvalidStagingParent, clean, err))
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", stageError(StageInput,
			fmt.Errorf("%w: %q must be a directory, not a symlink or file", ErrInvalidStagingParent, clean))
	}

	return clean, nil
}

// readManifestFile 从解包根内有界读取 manifest.json。
//
// declared 是 ZIP 头声明的解压字节数，limit 是调用方额外声明的清单上限。
// 解包阶段已保证实际字节数与声明一致，这里仍检查解出文件的大小与类型，
// 并额外读取一个字节确认没有超出上限。
func readManifestFile(root *os.Root, declared uint64, limit int64) (data []byte, retErr error) {
	local, err := filepath.Localize(manifest.Filename)
	if err != nil {
		return nil, stageError(StageManifest,
			fmt.Errorf("%w: %q: %w", ErrMissingManifest, manifest.Filename, err))
	}

	file, err := root.Open(local)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, stageError(StageManifest,
				fmt.Errorf("%w: %q", ErrMissingManifest, manifest.Filename))
		}

		return nil, stageError(StageExtract, fmt.Errorf("open extracted manifest: %w", err))
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			retErr = errors.Join(retErr, stageError(StageExtract, fmt.Errorf("close extracted manifest: %w", closeErr)))
		}
	}()

	info, err := file.Stat()
	if err != nil {
		return nil, stageError(StageExtract, fmt.Errorf("stat extracted manifest: %w", err))
	}
	if !info.Mode().IsRegular() || info.Size() < 0 || uint64(info.Size()) != declared {
		return nil, stageError(StageExtract,
			fmt.Errorf("extracted manifest does not match declared size %d", declared))
	}
	if info.Size() > limit {
		return nil, stageError(StageManifest,
			fmt.Errorf("%w: got %d bytes, limit %d", ErrManifestTooLarge, info.Size(), limit))
	}

	data, err = io.ReadAll(io.LimitReader(file, limit))
	if err != nil {
		return nil, stageError(StageExtract, fmt.Errorf("read extracted manifest: %w", err))
	}

	// 上限外的额外字节说明声明大小或限额不一致，不能把截断内容交给解析器。
	var extra [1]byte
	n, readErr := file.Read(extra[:])
	if n > 0 {
		return nil, stageError(StageManifest,
			fmt.Errorf("%w: limit %d", ErrManifestTooLarge, limit))
	}
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, stageError(StageExtract, fmt.Errorf("read extracted manifest: %w", readErr))
	}

	return data, nil
}

// verifyEntry 确认入口是暂存根内的普通非空文件。
func verifyEntry(root *os.Root, entry string) error {
	local, err := localizeResource(entry)
	if err != nil {
		return stageError(StageValidation, fmt.Errorf("%w: %q: %w", ErrInvalidEntry, entry, err))
	}

	info, err := root.Stat(local)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return stageError(StageValidation, fmt.Errorf("%w: %q", ErrMissingEntry, entry))
		}

		return stageError(StageValidation, fmt.Errorf("stat entry %q: %w", entry, err))
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 {
		return stageError(StageValidation, fmt.Errorf("%w: %q", ErrInvalidEntry, entry))
	}

	return nil
}

// verifyIcon 确认清单声明的图标存在且是普通文件；未声明图标时不检查。
func verifyIcon(root *os.Root, icon string) error {
	if icon == "" {
		return nil
	}

	local, err := localizeResource(icon)
	if err != nil {
		return stageError(StageValidation, fmt.Errorf("%w: %q: %w", ErrMissingIcon, icon, err))
	}

	info, err := root.Stat(local)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return stageError(StageValidation, fmt.Errorf("%w: %q", ErrMissingIcon, icon))
		}

		return stageError(StageValidation, fmt.Errorf("stat icon %q: %w", icon, err))
	}
	if !info.Mode().IsRegular() {
		return stageError(StageValidation, fmt.Errorf("%w: %q", ErrMissingIcon, icon))
	}

	return nil
}

// verifyProcess 确认清单登记的辅助程序及工作目录均为暂存根内的普通对象。
func verifyProcess(root *os.Root, process manifest.Process) error {
	if err := verifyProcessPath(root, process.Path, false); err != nil {
		return fmt.Errorf("install: process %q: %w", process.ID, err)
	}
	if process.WorkingDirectory != "" {
		if err := verifyProcessPath(root, process.WorkingDirectory, true); err != nil {
			return fmt.Errorf("install: process %q working directory: %w", process.ID, err)
		}
	}

	return nil
}

// verifyProcessPath 检查路径的每一级父目录与最终对象，避免链接或重解析点
// 把辅助程序路径带出插件版本目录。
func verifyProcessPath(root *os.Root, logical string, directory bool) error {
	local, err := localizeResource(logical)
	if err != nil {
		return fmt.Errorf("%w: invalid path: %w", ErrInvalidProcess, err)
	}
	parts := strings.Split(local, string(filepath.Separator))
	accumulated := ""
	for index, part := range parts {
		if part == "" {
			return fmt.Errorf("%w: invalid path", ErrInvalidProcess)
		}
		accumulated = filepath.Join(accumulated, part)
		info, err := root.Lstat(accumulated)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("%w: path is missing", ErrInvalidProcess)
			}
			return fmt.Errorf("%w: inspect path: %w", ErrInvalidProcess, err)
		}
		if iconPathUnsafe(info) {
			return fmt.Errorf("%w: path contains an unsafe entry", ErrInvalidProcess)
		}
		if index < len(parts)-1 && !info.IsDir() {
			return fmt.Errorf("%w: path parent is not a directory", ErrInvalidProcess)
		}
		if index == len(parts)-1 {
			if directory && !info.IsDir() {
				return fmt.Errorf("%w: working directory is not a directory", ErrInvalidProcess)
			}
			if !directory && (!info.Mode().IsRegular() || info.Size() <= 0) {
				return fmt.Errorf("%w: executable is not a non-empty regular file", ErrInvalidProcess)
			}
		}
	}

	return nil
}

// VerifyProcess 在启动辅助程序前复核版本根内的清单路径。
//
// 安装准备阶段已经执行同样检查；启动前再次复核用于覆盖运行期间文件被
// 替换或链接化的情况，失败时不执行目标程序。
func VerifyProcess(ctx context.Context, rootPath string, process manifest.Process) (retErr error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := checkContext(ctx, StageValidation); err != nil {
		return err
	}
	if err := checkBundleRoot(ctx, rootPath); err != nil {
		return err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return fmt.Errorf("install: open process root: %w", err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("install: close process root: %w", err))
		}
	}()
	if err := verifyProcess(root, process); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	return nil
}

// localizeResource 把清单中的规范化包内路径映射为本地相对路径。
func localizeResource(logical string) (string, error) {
	local, err := filepath.Localize(logical)
	if err != nil {
		return "", err
	}
	if !filepath.IsLocal(local) {
		return "", fmt.Errorf("path %q is not local", logical)
	}

	return local, nil
}

// removeStagingDir 只删除 parent 直属下的暂存子目录。
func removeStagingDir(dir, parent string) error {
	rel, err := filepath.Rel(parent, dir)
	if err != nil || rel == "." || rel == ".." ||
		filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		if err == nil {
			err = fmt.Errorf("staging directory %q is not inside %q", dir, parent)
		}

		return stageError(StageCleanup, fmt.Errorf("%w: %w", ErrCleanup, err))
	}

	if err := os.RemoveAll(dir); err != nil {
		return stageError(StageCleanup, fmt.Errorf("%w: remove %q: %w", ErrCleanup, dir, err))
	}

	return nil
}

// checkContext 在阶段边界传播取消错误，并保留阶段分类。
func checkContext(ctx context.Context, stage Stage) error {
	if err := ctx.Err(); err != nil {
		return stageError(stage, err)
	}

	return nil
}

// stageError 为底层错误附加阶段分类；nil 错误保持为 nil。
func stageError(stage Stage, err error) error {
	if err == nil {
		return nil
	}

	return &Error{Stage: stage, Err: err}
}

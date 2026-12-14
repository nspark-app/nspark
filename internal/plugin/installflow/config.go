package installflow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

const (
	// storeDirname 是本轮内部工程选择的固定安装子目录名。
	//
	// 它和 Scope.DataDir() 一起构成默认安装根，但不是用户确认的公开存储
	// 协议；调用方仍可通过 Options.OpenStore 注入其他实现。
	storeDirname = "plugins"

	// localHostAPIVersion 是本轮无能力包内部安装登记的兼容标记。
	//
	// 1 不表示公开 Host API v1 的方法表、权限或运行接口已经发布；在真正
	// 运行插件前必须按真实运行合同重新校验。
	localHostAPIVersion = 1

	// localNSGoVersion 是首发组合根显式选择的 NSGo 运行时版本。
	localNSGoVersion = "0.5.0"
)

// errInvalidPluginDataDir 表示 dataDir 或其固定子目录无效、无法访问或初始化失败。
var errInvalidPluginDataDir = errors.New("app: invalid plugin data directory")

// Options 是组合根注入的本地安装依赖。
//
// Policy 描述宿主兼容基线与归档边界；OpenStore 接收 NSGo Scope.DataDir，
// 返回该数据目录下固定安装根的 Store。两者都由调用方显式提供，未配置时
// 安装模块应保持不可用，而不是由本包猜测宿主能力。
type Options struct {
	// Policy 是一次安装准备的宿主与资源限额。
	Policy install.Policy
	// OpenStore 打开 dataDir 对应的安装根；第二参是 Scope.DataDir，
	// 不是任意用户包路径，也不是最终安装根。
	OpenStore func(context.Context, string) (*install.Store, error)
	// RunDataMigration 在确认阶段执行受控迁移入口。回调负责关闭旧运行会话、
	// 创建并运行候选迁移会话；返回的代次必须来自传入 Session。
	RunDataMigration func(context.Context, *install.Session) (*pluginstorage.DataMigration, func(), error)
	// UninstallCleanup 提供应用层在卸载提交后清理宿主资源的回调。
	// 回调运行在安装 worker，必须自行把图线程资源投递回拥有它的线程。
	UninstallCleanup UninstallCleanupHooks
}

// UninstallCleanupHooks 描述卸载后由宿主负责的持久化清理步骤。
// 两个回调均未配置时，新卸载只登记目录清理。已登记的宿主步骤缺少回调时保留待重试。
type UninstallCleanupHooks struct {
	ClearStorage func(context.Context, string) error
	ResetGrants  func(context.Context, string) error
}

// DefaultPolicy 返回正式本地安装使用的显式策略副本。
//
// 每次调用都新建 Limits、Host 和空能力切片，调用方可以继续修改自己的
// 副本而不影响其他调用。资源上限是本轮工程边界，不是正式插件数据总配额；
// 空能力集合表示本轮只能预览和登记无能力包，不表示用户已经授权任何能力。
func DefaultPolicy() install.Policy {
	return install.Policy{
		Limits: archive.Limits{
			// ZIP 与中央目录读取边界。
			ArchiveBytes:       256 << 20,
			DirectoryReadBytes: 8 << 20,
			Entries:            4096,
			PathBytes:          512,
			Depth:              20,
			// 单文件与解包总量边界。
			FileBytes:        128 << 20,
			TotalBytes:       512 << 20,
			CompressionRatio: 1000,
		},
		ManifestBytes: 256 << 10,
		Host: manifest.Host{
			APIVersion:   localHostAPIVersion,
			NSGoVersion:  localNSGoVersion,
			Capabilities: []string{},
		},
	}
}

// OpenLocalStore 打开 dataDir 内固定的 plugins 安装根。
//
// dataDir 必须是已存在的绝对普通目录；本函数不创建 dataDir，只会在逐段
// 检查通过后创建它下面的固定 plugins 子目录。检查使用 os.OpenRoot 限制
// 在 dataDir 内，并拒绝链接、junction 和其他重解析点；同名普通文件或未知
// 目录不会被接管，失败时保留现场，不执行任何猜测性删除。
//
// 全部检查通过后才调用既有 install.OpenStore，由后者负责文件锁、恢复、
// 快照和关闭协议。本函数只创建固定目录，不启动 goroutine、不执行包内代码；
// 它不声称抵抗同一用户下的 TOCTOU，也不构成 OS 级沙箱。
func OpenLocalStore(ctx context.Context, dataDir string) (*install.Store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	// 非 Windows 平台没有 Store 所需原语，明确沿用既有哨兵而不做推广。
	if err := localPluginStorePlatformError(); err != nil {
		return nil, err
	}
	// 预取消的调用不得在磁盘上留下任何新目录。
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cleanDataDir, err := validateLocalPluginDataDir(dataDir)
	if err != nil {
		return nil, err
	}

	root, err := os.OpenRoot(cleanDataDir)
	if err != nil {
		return nil, fmt.Errorf("%w: open plugin data dir %q: %w", errInvalidPluginDataDir, cleanDataDir, err)
	}
	ensureErr := ensureLocalPluginDirectory(ctx, root)
	if ensureErr == nil {
		ensureErr = verifyLocalPluginDirectory(root)
	}
	// 初始化 I/O 和句柄关闭失败保留目录上下文；显式取消仍由 ensureErr 原样传播。
	// 先关闭再交给 install.OpenStore 重新加锁，不包装后者的锁、恢复或元数据错误。
	closeErr := root.Close()
	if closeErr != nil {
		closeErr = fmt.Errorf("%w: close plugin data dir %q: %w", errInvalidPluginDataDir, cleanDataDir, closeErr)
	}
	if err := errors.Join(ensureErr, closeErr); err != nil {
		return nil, err
	}

	pluginRoot := filepath.Join(cleanDataDir, storeDirname)
	if !filepath.IsAbs(pluginRoot) {
		return nil, fmt.Errorf("%w: plugin root %q is not absolute", errInvalidPluginDataDir, pluginRoot)
	}

	return install.OpenStore(ctx, pluginRoot)
}

// validateLocalPluginDataDir 逐段检查 dataDir 及其祖先是否为普通目录。
//
// Windows 上通过 FileInfo.Sys 的 Win32 属性优先识别重解析点，避免把
// junction 等名称代理误认为普通目录；其他平台退回 ModeSymlink 与
// ModeIrregular。任何权限或路径错误原样返回，不尝试修复或替换路径。
func validateLocalPluginDataDir(dataDir string) (string, error) {
	if dataDir == "" || !filepath.IsAbs(dataDir) {
		return "", fmt.Errorf("%w: %q must be an absolute path", errInvalidPluginDataDir, dataDir)
	}

	clean := filepath.Clean(dataDir)
	// 从目标向上收集到卷/共享根，再自上而下检查；不跟随任何链接。
	for current := clean; ; {
		info, err := os.Lstat(current)
		if err != nil {
			return "", fmt.Errorf("%w: inspect %q: %w", errInvalidPluginDataDir, current, err)
		}
		if pluginPathUnsafe(info) {
			return "", fmt.Errorf("%w: %q is a link or reparse point", errInvalidPluginDataDir, current)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("%w: %q is not a directory", errInvalidPluginDataDir, current)
		}

		parent := filepath.Dir(current)
		if parent == current {
			break
		}
		current = parent
	}

	return clean, nil
}

// ensureLocalPluginDirectory 在 dataDir 根内检查或创建固定 plugins 目录。
//
// 已存在时只接受普通目录；不存在时才调用 Root.Mkdir。创建后再次 Lstat
// 复核，失败保留现场。更新/替换同名文件或删除旧目录都不在本函数职责内。
func ensureLocalPluginDirectory(ctx context.Context, root *os.Root) error {
	info, err := root.Lstat(storeDirname)
	switch {
	case err == nil:
		return requireLocalPluginDirectory(storeDirname, info)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%w: inspect plugin directory %q: %w", errInvalidPluginDataDir, storeDirname, err)
	}

	// 创建前再检查一次取消，避免预取消之后才落盘。
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Mkdir(storeDirname, 0o700); err != nil {
		return fmt.Errorf("%w: create plugin directory %q: %w", errInvalidPluginDataDir, storeDirname, err)
	}

	info, err = root.Lstat(storeDirname)
	if err != nil {
		return fmt.Errorf("%w: inspect created plugin directory %q: %w", errInvalidPluginDataDir, storeDirname, err)
	}

	return requireLocalPluginDirectory(storeDirname, info)
}

// verifyLocalPluginDirectory 通过 Root.OpenRoot 确认固定目录可打开。
//
// 这一步在创建/检查之后、install.OpenStore 之前执行，句柄关闭错误也会
// 返回；它不代替 Store 自己的锁与恢复检查。
func verifyLocalPluginDirectory(root *os.Root) error {
	child, err := root.OpenRoot(storeDirname)
	if err != nil {
		return fmt.Errorf("%w: open plugin directory %q: %w", errInvalidPluginDataDir, storeDirname, err)
	}
	if err := child.Close(); err != nil {
		return fmt.Errorf("%w: close plugin directory %q: %w", errInvalidPluginDataDir, storeDirname, err)
	}

	return nil
}

// requireLocalPluginDirectory 校验固定目录本身是普通目录而非链接。
func requireLocalPluginDirectory(name string, info fs.FileInfo) error {
	if info == nil || !info.IsDir() {
		return fmt.Errorf("%w: %q is not a directory", errInvalidPluginDataDir, name)
	}
	if pluginPathUnsafe(info) {
		return fmt.Errorf("%w: %q is a link or reparse point", errInvalidPluginDataDir, name)
	}

	return nil
}

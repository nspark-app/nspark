package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// 本地开发校验使用的临时资源上限。
//
// 这些数值只用于开发者工具尽早暴露明显异常的包，不是对外冻结的安装配额；
// 正式安装流水线应使用自己的策略配置。包体 256 MiB、中央目录读取预算
// 8 MiB、4096 个条目、单路径 512 字节、20 层、单文件 128 MiB、解包总量
// 512 MiB、压缩比 1000、清单 256 KiB。
const (
	devArchiveBytes       int64  = 256 << 20 // 256 MiB
	devDirectoryReadBytes int64  = 8 << 20   // 8 MiB
	devEntries                   = 4096
	devPathBytes                 = 512
	devDepth                     = 20
	devFileBytes          int64  = 128 << 20 // 128 MiB
	devTotalBytes         int64  = 512 << 20 // 512 MiB
	devCompressionRatio   uint64 = 1000
	devManifestBytes      int64  = 256 << 10 // 256 KiB
)

// checkTimeout 为单次本地校验设置明确期限，避免异常包让命令无限等待。
const checkTimeout = 30 * time.Second

// errUsage 标记参数或用法错误，由调用方映射为退出码 2。
var errUsage = errors.New("usage error")

// preparedPackage 是 check 需要的最小准备结果接口。
//
// install.Prepared 实现该接口；测试可以替换为不触碰真实包内容的桩。
type preparedPackage interface {
	Manifest() manifest.Manifest
	Close() error
}

// prepareFunc 与 install.Prepare 的调用形状一致，便于测试注入。
type prepareFunc func(ctx context.Context, filename, stagingParent string, policy install.Policy) (preparedPackage, error)

// prepareInstall 直接调用正式安装准备流程。
func prepareInstall(ctx context.Context, filename, stagingParent string, policy install.Policy) (preparedPackage, error) {
	prepared, err := install.Prepare(ctx, filename, stagingParent, policy)
	if prepared == nil {
		// 不把空指针装进接口；失败时非 nil owner 仍交给外层释放。
		return nil, err
	}
	return prepared, err
}

// checkOptions 是 check 子命令解析后的输入。
type checkOptions struct {
	filename       string
	hostAPIVersion uint32
	nsgoVersion    string
	capabilities   []string
	releaseTag     string
}

// runCheck 使用正式准备流程执行校验。
func runCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runCheckWithPrepare(ctx, args, prepareInstall, stdout, stderr)
}

// runCheckWithPrepare 解析参数、施加超时并执行校验，返回进程退出码。
func runCheckWithPrepare(ctx context.Context, args []string, prepare prepareFunc, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}

	opts, err := parseCheckFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}

	// Ctrl+C 由根 context 取消；这里再叠加明确期限，保证本地检查有界。
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	if err := checkPackage(ctx, opts, prepare, stdout); err != nil {
		// 错误文本可能来自包内清单或条目名，先转义控制字符再写终端。
		fmt.Fprintf(stderr, "nspark-dev check: %s\n", sanitizeTerminal(err.Error()))
		return exitFailure
	}

	return exitOK
}

// parseCheckFlags 沿用本地包命令的兼容参数校验；check 不接受更新演练参数。
func parseCheckFlags(args []string, stderr io.Writer) (checkOptions, error) {
	opts, err := parseLocalPackageFlags("check", args, stderr)
	return opts.checkOptions, err
}

// localPackageOptions 共享本地检查与安装演练的输入，更新包只用于 test-install。
type localPackageOptions struct {
	checkOptions
	update string
}

// parseLocalPackageFlags 统一处理显式宿主参数，避免两个命令的默认能力或版本规则漂移。
func parseLocalPackageFlags(command string, args []string, stderr io.Writer) (localPackageOptions, error) {
	usage := printCheckUsage
	if command == "test-install" {
		usage = printTestInstallUsage
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	// flag 错误可能包含输入的控制字符，统一转义后再写终端。
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	var (
		hostAPI    = fs.Uint64("host-api", 0, "调用方提供的宿主 Host API 版本（必填，正整数）")
		nsgo       = fs.String("nsgo", "", "调用方提供的宿主 NSGo 版本（必填，例如 0.5.0）")
		caps       stringList
		update     string
		releaseTag string
	)
	fs.Var(&caps, "capability", "调用方声明宿主支持的能力，可重复；默认空集合")
	if command == "test-install" {
		fs.StringVar(&update, "update", "", "在临时安装根中继续演练同一插件的新版本")
	} else {
		fs.Func("release-tag", "核对发布标签与包内版本", func(value string) error {
			if strings.TrimSpace(value) == "" {
				return errors.New("发布标签不能为空")
			}
			releaseTag = value
			return nil
		})
	}

	fail := func(message string) (localPackageOptions, error) {
		fmt.Fprintf(stderr, "nspark-dev %s: %s\n\n", command, sanitizeTerminal(message))
		usage(stderr)
		return localPackageOptions{}, errUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(stderr)
			return localPackageOptions{}, flag.ErrHelp
		}
		return fail(err.Error())
	}
	if fs.NArg() != 1 {
		return fail(fmt.Sprintf("需要且只能提供一个 .nspp 文件，实际收到 %d 个参数", fs.NArg()))
	}
	// 正整数要求同时保证参数被显式提供，示例值不能成为隐含宿主版本。
	if *hostAPI == 0 || *hostAPI > math.MaxUint32 {
		return fail(fmt.Sprintf("-host-api 必须是 1..%d 的整数", uint64(math.MaxUint32)))
	}
	if strings.TrimSpace(*nsgo) == "" {
		return fail("必须提供 -nsgo 宿主运行时版本")
	}
	var emptyUpdate bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "update" && strings.TrimSpace(update) == "" {
			emptyUpdate = true
		}
	})
	if emptyUpdate {
		return fail("-update 必须提供更新包路径")
	}

	return localPackageOptions{
		checkOptions: checkOptions{
			filename:       fs.Arg(0),
			hostAPIVersion: uint32(*hostAPI),
			nsgoVersion:    *nsgo,
			capabilities:   caps,
			releaseTag:     releaseTag,
		},
		update: update,
	}, nil
}

// stringList 收集可重复的字符串参数。
type stringList []string

// String 实现 flag.Value。
func (s *stringList) String() string {
	return strings.Join(*s, ",")
}

// Set 实现 flag.Value；空能力名视为用法错误。
func (s *stringList) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("能力名不能为空")
	}
	*s = append(*s, value)

	return nil
}

// newDevPolicy 组装开发者校验策略。
//
// host-api 与 nsgo 来自调用者输入，不内置当前宿主的支持版本；能力集合默认
// 为空，只有调用者显式声明才视为支持。返回的切片独立于调用者参数。
func newDevPolicy(hostAPI uint32, nsgo string, capabilities []string) install.Policy {
	return install.Policy{
		Limits: archive.Limits{
			ArchiveBytes:       devArchiveBytes,
			DirectoryReadBytes: devDirectoryReadBytes,
			Entries:            devEntries,
			PathBytes:          devPathBytes,
			Depth:              devDepth,
			FileBytes:          devFileBytes,
			TotalBytes:         devTotalBytes,
			CompressionRatio:   devCompressionRatio,
		},
		ManifestBytes: devManifestBytes,
		Host: manifest.Host{
			APIVersion:   hostAPI,
			NSGoVersion:  nsgo,
			Capabilities: slices.Clone(capabilities),
		},
	}
}

// checkPackage 创建独立临时父目录并调用准备流程。
func checkPackage(ctx context.Context, opts checkOptions, prepare prepareFunc, stdout io.Writer) error {
	return checkPackageIn(ctx, opts, prepare, stdout, "")
}

// checkPackageIn 在 tempBase 下创建新的临时父目录，调用准备流程，并在退出时
// 先关闭准备结果、再仅删除本命令创建的父目录。tempBase 为空时使用系统临时目录。
func checkPackageIn(ctx context.Context, opts checkOptions, prepare prepareFunc, stdout io.Writer, tempBase string) (err error) {
	policy := newDevPolicy(opts.hostAPIVersion, opts.nsgoVersion, opts.capabilities)

	parent, err := os.MkdirTemp(tempBase, "nspark-dev-check-*")
	if err != nil {
		return fmt.Errorf("创建临时父目录失败: %w", err)
	}

	var (
		prepared preparedPackage
		released bool
	)
	// 提前返回或 panic 时仍执行同样的释放顺序；正常路径会先显式释放。
	defer func() {
		if released {
			return
		}
		err = errors.Join(err, release(parent, prepared))
	}()

	prepared, err = prepare(ctx, opts.filename, parent, policy)
	if err != nil {
		return fmt.Errorf("校验插件包失败: %w", err)
	}
	if opts.releaseTag != "" {
		// 市场按完整版本匹配下载包，构建元数据和大小写也必须保留。
		if expected := "v" + prepared.Manifest().Version; opts.releaseTag != expected {
			return fmt.Errorf("发布标签 %q 与包内版本不符，应为 %q", opts.releaseTag, expected)
		}
	}

	// 先确认临时资源已释放，再向用户报告通过，避免“输出成功但清理失败”。
	if releaseErr := release(parent, prepared); releaseErr != nil {
		released = true
		return releaseErr
	}
	released = true

	if _, err := fmt.Fprintln(stdout, "校验通过: 包结构、清单与兼容性检查通过"); err != nil {
		return fmt.Errorf("写入校验结果失败: %w", err)
	}

	return nil
}

// release 先关闭准备结果，再只删除本命令创建的父目录。
//
// 只使用 os.Remove 删除父目录本身，不递归清理未知内容；关闭或删除失败都会
// 作为独立错误返回，供调用方一并传达。
func release(parent string, prepared preparedPackage) error {
	var errs []error
	if prepared != nil {
		if err := prepared.Close(); err != nil {
			errs = append(errs, fmt.Errorf("关闭准备结果失败: %w", err))
		}
	}
	if err := os.Remove(parent); err != nil {
		errs = append(errs, fmt.Errorf("删除临时父目录失败: %w", err))
	}

	return errors.Join(errs...)
}

// printCheckUsage 输出 check 子命令用法。
func printCheckUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev check [选项] <package.nspp>

校验本地 .nspp 插件包。只读取本地文件，不安装、不执行包内代码、
不下载、不联网，也不注册任何内容。

选项:
  -host-api uint
        调用方提供的宿主 Host API 版本，必须显式给出。示例中的 1
        只是调用者输入，不代表当前宿主支持该版本
  -nsgo string
        调用方提供的宿主 NSGo 版本，例如 0.5.0
  -capability name
        调用方声明宿主支持的能力，可重复；默认不声明任何能力
  -release-tag string
        可选，发布标签必须与 v 加包内完整版本精确一致，例如 v0.1.0

退出码:
  0  校验通过
  1  校验、IO 或清理失败
  2  参数或用法错误
`)
}

// sanitizeTerminal 把控制字符转义为可见形式，避免错误文本中的 ANSI 序列
// 或其它控制字符直接驱动终端。保留换行和制表符。
func sanitizeTerminal(text string) string {
	text = strings.ToValidUTF8(text, "�")

	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		switch {
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}

	return b.String()
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"path/filepath"
	"strings"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/project"
	"github.com/nspark-dev/nspark/internal/plugin/tsxtypes"
)

// createTimeout 为创建最小项目设置明确期限，避免异常文件系统让命令无限等待。
const createTimeout = time.Minute

// defaultPluginVersion 是 create 未显式指定 -version 时的插件版本。
const defaultPluginVersion = "0.1.0"

// defaultPluginCategory 只用于新建模板；解析既有清单时不补默认分类。
const defaultPluginCategory = "其他工具"

// createOptions 是 create 子命令解析后的输入。
type createOptions struct {
	directory      string
	id             string
	name           string
	version        string
	category       string
	example        string
	hostAPIVersion uint32
	nsgoVersion    string
}

// createProjectFunc 与 project.Create 的调用形状一致，便于测试注入桩。
//
// 注入只发生在本次调用参数中，不修改包级状态，也不并行共享可变对象。
type createProjectFunc func(context.Context, string, project.CreateOptions) (manifest.Manifest, error)

// runCreate 使用正式项目创建流程。
func runCreate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runCreateConfigured(ctx, args, project.Create, tsxtypes.Sync, stdout, stderr)
}

// runCreateWith 供测试注入创建流程，不执行编辑器类型生成。
func runCreateWith(ctx context.Context, args []string, create createProjectFunc, stdout, stderr io.Writer) int {
	return runCreateConfigured(ctx, args, create, nil, stdout, stderr)
}

// runCreateConfigured 解析参数、施加超时并创建项目，返回进程退出码。
func runCreateConfigured(
	ctx context.Context,
	args []string,
	create createProjectFunc,
	sync syncTypesFunc,
	stdout, stderr io.Writer,
) int {
	if ctx == nil {
		ctx = context.Background()
	}

	opts, err := parseCreateFlags(args, stdout, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}

		return exitUsage
	}

	// Ctrl+C 由根 context 取消；这里再叠加明确期限，保证创建有界。
	ctx, cancel := context.WithTimeout(ctx, createTimeout)
	defer cancel()

	// 参数无效时 project.Create 在写入任何文件前返回；项目创建成功时目录与
	// 写入句柄也都已关闭，因此这里才是可安全报告结果的位置。
	if _, err := create(ctx, opts.directory, project.CreateOptions{
		ID:             opts.id,
		Name:           opts.name,
		Version:        opts.version,
		Category:       opts.category,
		Example:        opts.example,
		HostAPIVersion: opts.hostAPIVersion,
		NSGoVersion:    opts.nsgoVersion,
	}); err != nil {
		// 参数类错误映射为用法错误；文件系统、IO 与清理失败仍返回 1。
		code := exitFailure
		if isCreateUsageError(err) {
			code = exitUsage
		}
		fmt.Fprintf(stderr, "nspark-dev create: %s\n", sanitizeTerminal(err.Error()))

		return code
	}

	// 类型声明生成失败不回滚已创建项目；明确报告副作用并提示重试命令。
	if sync != nil {
		if _, err := sync(opts.directory); err != nil {
			fmt.Fprintf(stderr,
				"nspark-dev create: 项目已创建，但类型声明生成失败: %s；可运行 nspark-dev types %s 重试\n",
				sanitizeTerminal(err.Error()), sanitizeTerminal(opts.directory))

			return exitFailure
		}
	}

	// 输出本身失败时项目目录可能已经生成，必须如实说明副作用。
	if _, err := fmt.Fprintf(stdout, "已创建插件项目: %s\n", sanitizeTerminal(opts.directory)); err != nil {
		fmt.Fprintf(stderr, "nspark-dev create: 写入创建结果失败: %s；项目可能已经创建: %s\n",
			sanitizeTerminal(err.Error()), sanitizeTerminal(opts.directory))

		return exitFailure
	}
	if sync != nil {
		if _, err := fmt.Fprintf(stdout, "已写入 TypeScript 类型声明: %s\n",
			sanitizeTerminal(filepath.Join(opts.directory, ".nsgo", "types"))); err != nil {
			fmt.Fprintf(stderr, "nspark-dev create: 写入类型声明结果失败: %s；项目已创建且类型已生成: %s\n",
				sanitizeTerminal(err.Error()), sanitizeTerminal(opts.directory))

			return exitFailure
		}
	}

	return exitOK
}

// isCreateUsageError 判断错误是否来自创建参数校验。
//
// 这两类错误都由现有 manifest.Parse 在创建目录前返回，不在 CLI 另写清单规则。
func isCreateUsageError(err error) bool {
	return errors.Is(err, project.ErrInvalidOptions) || errors.Is(err, project.ErrUnsupportedNSGo)
}

// parseCreateFlags 校验 create 的显式参数；参数无效时不产生文件系统副作用。
func parseCreateFlags(args []string, stdout, stderr io.Writer) (createOptions, error) {
	fs := flag.NewFlagSet("create", flag.ContinueOnError)
	// flag 默认会直接写错误并可能带控制字符；统一改为本地转义输出。
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	var (
		id       = fs.String("id", "", "插件 ID（必填，反向域名形式）")
		name     = fs.String("name", "", "插件显示名称（必填）")
		version  = fs.String("version", defaultPluginVersion, "插件语义化版本")
		category = fs.String("category", defaultPluginCategory, "插件分类（可选，最多 32 个 Unicode 字符，可留空或自定义）")
		example  = fs.String("example", "minimal", "按权限选择示例")
		hostAPI  = fs.Uint64("host-api", 0, "调用方提供的宿主 Host API 版本（必填，正整数）")
		nsgo     = fs.String("nsgo", "", "调用方提供的宿主 NSGo 编译器版本（必填，本轮必须是 0.5.0）")
	)

	fail := func(message string) (createOptions, error) {
		fmt.Fprintf(stderr, "nspark-dev create: %s\n\n", sanitizeTerminal(message))
		printCreateUsage(stderr)

		return createOptions{}, errUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			// 显式请求的帮助属于正常输出，写到 stdout 并退出 0。
			printCreateUsage(stdout)

			return createOptions{}, flag.ErrHelp
		}

		return fail(err.Error())
	}
	if fs.NArg() != 1 {
		return fail(fmt.Sprintf("需要且只能提供一个新项目目录，实际收到 %d 个参数", fs.NArg()))
	}
	if strings.TrimSpace(fs.Arg(0)) == "" {
		return fail("项目目录不能为空")
	}
	if strings.TrimSpace(*id) == "" {
		return fail("必须提供 -id 插件 ID")
	}
	if strings.TrimSpace(*name) == "" {
		return fail("必须提供 -name 插件显示名称")
	}
	if strings.TrimSpace(*version) == "" {
		return fail("-version 不能为空")
	}
	if *example == "" {
		return fail("-example 不能为空")
	}
	// 正整数要求同时保证参数被显式提供，示例值不能成为隐含宿主版本。
	if *hostAPI == 0 || *hostAPI > math.MaxUint32 {
		return fail(fmt.Sprintf("-host-api 必须是 1..%d 的整数", uint64(math.MaxUint32)))
	}
	if strings.TrimSpace(*nsgo) == "" {
		return fail("必须提供 -nsgo 编译器版本")
	}
	// 编译器版本严格匹配：不把旧版本配置伪装成旧编译器，也不隐式补默认值。
	if *nsgo != project.SupportedNSGoVersion {
		return fail(fmt.Sprintf("本轮只支持 NSGo %s，收到 %q", project.SupportedNSGoVersion, *nsgo))
	}

	return createOptions{
		directory:      fs.Arg(0),
		id:             *id,
		name:           *name,
		version:        *version,
		category:       *category,
		example:        *example,
		hostAPIVersion: uint32(*hostAPI),
		nsgoVersion:    *nsgo,
	}, nil
}

// printCreateUsage 输出 create 子命令用法。
func printCreateUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev create [选项] <新项目目录>

在不存在的目标目录中创建最小 NSpark 插件项目，默认不申请任何能力。
目标已存在（即使为空）也会拒绝；不执行插件、不联网，也不生成图标。
创建成功后同时写入 .nsgo/types 与 tsconfig.json，供 GoLand 等编辑器使用。

选项:
  -id string
        插件 ID，必填，使用小写点分反向域名形式，例如 dev.example.minimal
  -name string
        插件显示名称，必填
  -version string
        插件语义化版本，默认 0.1.0
  -category string
        插件分类，可选，默认“其他工具”；最多 32 个 Unicode 字符，可留空或自定义
  -example string
        默认 minimal（无权限）。可选 storage、resource、file-read、file-write、network、open-url、window、background
        每个示例仅声明对应能力，须安装并授权才能使用
  -host-api uint
        调用方提供的宿主 Host API 版本，必填正整数；示例值不代表宿主已发布该版本
  -nsgo string
        调用方提供的宿主 NSGo 编译器版本，必填且必须是 0.5.0

退出码:
  0  项目创建成功
  1  创建、IO 或清理失败
  2  参数或用法错误
`)
}

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// packTimeout 是单次打包的明确期限。
//
// 公开编译器没有 context 参数，超时只能在编译前后的读取与写入边界检查，
// 不能声称可以强制打断纯 CPU 编译阶段。
const packTimeout = 2 * time.Minute

// packOptions 是 pack 子命令解析后的输入。
type packOptions struct {
	directory      string
	source         string
	output         string
	hostAPIVersion uint32
	nsgoVersion    string
	capabilities   []string
	resources      []string
}

// packProjectFunc 与 project.Pack 的调用形状一致，便于测试注入桩。
//
// 注入只发生在本次调用参数中，不修改包级状态，也不并行共享可变对象。
type packProjectFunc func(context.Context, string, string, project.PackOptions) (manifest.Manifest, error)

// resourceList 收集可重复的 -resource 参数。
type resourceList []string

// String 实现 flag.Value。
func (r *resourceList) String() string {
	return strings.Join(*r, ",")
}

// Set 实现 flag.Value；空资源路径视为用法错误。
func (r *resourceList) Set(value string) error {
	if strings.TrimSpace(value) == "" {
		return errors.New("资源路径不能为空")
	}
	*r = append(*r, value)

	return nil
}

// runPack 使用正式项目打包流程。
func runPack(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runPackWith(ctx, args, project.Pack, stdout, stderr)
}

// runPackWith 解析参数、施加两分钟期限并打包项目，返回进程退出码。
func runPackWith(ctx context.Context, args []string, pack packProjectFunc, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}

	opts, err := parsePackFlags(args, stdout, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}

		return exitUsage
	}

	// Ctrl+C 由根 context 取消；这里再叠加两分钟明确期限。
	ctx, cancel := context.WithTimeout(ctx, packTimeout)
	defer cancel()

	// 显式传入宿主支持集；能力匹配只是支持集合，不代表用户授权。
	m, err := pack(ctx, opts.directory, opts.output, project.PackOptions{
		Source:    opts.source,
		Resources: slices.Clone(opts.resources),
		Policy:    newDevPolicy(opts.hostAPIVersion, opts.nsgoVersion, opts.capabilities),
	})
	if err != nil {
		fmt.Fprintf(stderr, "nspark-dev pack: %s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}

	// 打包成功时源目录句柄、校验暂存与打包暂存均已释放；输出失败仍须说明
	// 包文件可能已经发布，不能假称没有副作用。
	if _, err := fmt.Fprintf(stdout, "已打包插件包: %s (id=%s, version=%s)\n",
		sanitizeTerminal(opts.output), sanitizeTerminal(m.ID), sanitizeTerminal(m.Version)); err != nil {
		fmt.Fprintf(stderr, "nspark-dev pack: 写入打包结果失败: %s；插件包可能已经生成: %s\n",
			sanitizeTerminal(err.Error()), sanitizeTerminal(opts.output))

		return exitFailure
	}

	return exitOK
}

// parsePackFlags 校验 pack 的显式参数；参数无效时不产生文件系统副作用。
func parsePackFlags(args []string, stdout, stderr io.Writer) (packOptions, error) {
	fs := flag.NewFlagSet("pack", flag.ContinueOnError)
	// flag 默认会直接写错误并可能带控制字符；统一改为本地转义输出。
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	var (
		hostAPI   = fs.Uint64("host-api", 0, "调用方提供的宿主 Host API 版本（必填，正整数）")
		nsgo      = fs.String("nsgo", "", "调用方提供的宿主 NSGo 编译器版本（必填，本轮必须是 0.5.0）")
		source    = fs.String("source", project.DefaultSource, "项目根内的源入口")
		output    = fs.String("output", "", "输出 .nspark 文件路径（必填）")
		caps      stringList
		resources resourceList
	)
	fs.Var(&caps, "capability", "调用方声明宿主支持的能力，可重复；默认空集合")
	fs.Var(&resources, "resource", "显式包含的根内规范相对文件或目录，可重复")

	fail := func(message string) (packOptions, error) {
		fmt.Fprintf(stderr, "nspark-dev pack: %s\n\n", sanitizeTerminal(message))
		printPackUsage(stderr)

		return packOptions{}, errUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			// 显式请求的帮助属于正常输出，写到 stdout 并退出 0。
			printPackUsage(stdout)

			return packOptions{}, flag.ErrHelp
		}

		return fail(err.Error())
	}
	if fs.NArg() != 1 {
		return fail(fmt.Sprintf("需要且只能提供一个项目目录，实际收到 %d 个参数", fs.NArg()))
	}
	if strings.TrimSpace(fs.Arg(0)) == "" {
		return fail("项目目录不能为空")
	}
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
	if strings.TrimSpace(*source) == "" {
		return fail("-source 不能为空")
	}
	if strings.TrimSpace(*output) == "" {
		return fail("必须提供 -output 输出文件路径")
	}

	return packOptions{
		directory:      fs.Arg(0),
		source:         *source,
		output:         *output,
		hostAPIVersion: uint32(*hostAPI),
		nsgoVersion:    *nsgo,
		capabilities:   slices.Clone(caps),
		resources:      slices.Clone(resources),
	}, nil
}

// printPackUsage 输出 pack 子命令用法。
func printPackUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev pack [选项] <项目目录>

读取项目 manifest.json，用 NSGo 0.5.0 的公开 tsx/bundler 编译源入口，
收集图标与显式资源，生成新的 .nspark 包。不执行插件、bundle 或辅助程序，
不运行 npm/shell，不联网，不改写源清单或源码；仅发布指定输出。
若输出位于项目内，会新增该包文件。

选项:
  -host-api uint
        调用方提供的宿主 Host API 版本，必填正整数
  -nsgo string
        调用方提供的宿主 NSGo 编译器版本，必填且必须是 0.5.0
  -output path
        必填的 .nspark 输出文件路径；父目录必须已存在，已有文件一律拒绝
  -source path
        项目根内的源入口，默认 src/main.tsx
  -resource path
        显式包含的根内规范相对文件或目录，可重复；目录递归收集
  -capability name
        调用方声明宿主支持的能力，可重复；默认空集合，匹配不表示用户授权

退出码:
  0  打包成功且资源已释放
  1  编译、输入、校验、写入或清理失败
  2  参数或用法错误
`)
}

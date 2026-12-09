package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/tsxtypes"
)

// typesOptions 是 types 子命令解析后的输入。
type typesOptions struct {
	directory string
}

// syncTypesFunc 与 tsxtypes.Sync 的调用形状一致，便于测试注入桩。
type syncTypesFunc func(string) (bool, error)

// runTypes 使用正式类型声明生成流程。
func runTypes(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runTypesWith(ctx, args, tsxtypes.Sync, stdout, stderr)
}

// runTypesWith 解析参数并写入编辑器类型声明，返回进程退出码。
func runTypesWith(ctx context.Context, args []string, sync syncTypesFunc, stdout, stderr io.Writer) int {
	opts, err := parseTypesFlags(args, stdout, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}

		return exitUsage
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		fmt.Fprintf(stderr, "nspark-dev types: %s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}
	if sync == nil {
		fmt.Fprintln(stderr, "nspark-dev types: 类型生成入口不可用")

		return exitFailure
	}

	created, err := sync(opts.directory)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		fmt.Fprintf(stderr, "nspark-dev types: %s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}

	if _, err := fmt.Fprintf(stdout, "已写入 TypeScript 类型声明: %s\n",
		sanitizeTerminal(filepath.Join(opts.directory, ".nsgo", "types"))); err != nil {
		fmt.Fprintf(stderr, "nspark-dev types: 写入结果失败: %s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}
	if created {
		fmt.Fprintln(stdout, "已创建 tsconfig.json")
	} else {
		fmt.Fprintln(stdout, "已保留现有 tsconfig.json")
	}

	return exitOK
}

// parseTypesFlags 校验 types 的显式参数；参数无效时不写文件。
func parseTypesFlags(args []string, stdout, stderr io.Writer) (typesOptions, error) {
	fs := flag.NewFlagSet("types", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	fail := func(message string) (typesOptions, error) {
		fmt.Fprintf(stderr, "nspark-dev types: %s\n\n", sanitizeTerminal(message))
		printTypesUsage(stderr)

		return typesOptions{}, errUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printTypesUsage(stdout)

			return typesOptions{}, flag.ErrHelp
		}

		return fail(err.Error())
	}
	if fs.NArg() != 1 {
		return fail(fmt.Sprintf("需要且只能提供一个项目目录，实际收到 %d 个参数", fs.NArg()))
	}
	if strings.TrimSpace(fs.Arg(0)) == "" {
		return fail("项目目录不能为空")
	}

	return typesOptions{directory: fs.Arg(0)}, nil
}

// printTypesUsage 输出 types 子命令用法。
func printTypesUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev types [选项] <项目目录>

生成 .nsgo/types 与 .nsgo/tsconfig.json；项目没有 tsconfig.json 时创建
一个继承 .nsgo/tsconfig.json 的配置。GoLand 和 VS Code 据此解析
"nsgo"、"nsgo/ui" 等模块的类型提示。不执行插件、不安装、不联网。

退出码:
  0  类型声明写入成功
  1  目录、写入或清理失败
  2  参数或用法错误
`)
}

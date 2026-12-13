// Command nspark-dev 是 NSpark 插件开发者的本地工具。
//
// create 创建最小项目，run 和 preview 打开独立开发窗，types 生成编辑器类型声明，
// pack 编译并打包为 .nspp，check 校验本地包，test-install 在独立临时目录中
// 演练版本提交和更新。
// 除 run 和 preview 执行开发者本机热 bundle 外，其余命令都不执行包内代码、不联网，
// 也不修改正式用户安装目录。
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
)

// 进程退出码，沿用 Unix 约定：0 成功，1 运行时失败，2 用法错误。
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

// main 是组合根：只负责创建可取消的根 context、调用 run 并映射退出码。
func main() {
	// Ctrl+C 取消正在进行的本地检查；stop 释放信号监听资源。
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	// os.Exit 不会执行 defer，因此必须先显式释放信号监听。
	stop()
	os.Exit(code)
}

// run 分发子命令并返回进程退出码，便于测试时不启动真实进程。
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printRootUsage(stderr)
		return exitUsage
	}

	switch args[0] {
	case "create":
		return runCreate(ctx, args[1:], stdout, stderr)
	case "pack":
		return runPack(ctx, args[1:], stdout, stderr)
	case "run", "preview":
		return runPreview(ctx, args[0], args[1:], stdout, stderr)
	case "logs":
		return runLogs(ctx, args[1:], stdout, stderr)
	case "resources":
		return runResources(ctx, args[1:], stdout, stderr)
	case "types":
		return runTypes(ctx, args[1:], stdout, stderr)
	case "check":
		return runCheck(ctx, args[1:], stdout, stderr)
	case "test-install":
		return runTestInstall(ctx, args[1:], stdout, stderr)
	case "catalog-check":
		return runCatalogCheck(ctx, args[1:], stdout, stderr)
	case "help", "-h", "--help":
		printRootUsage(stdout)
		return exitOK
	default:
		// %q 会转义未知命令中的控制字符，避免直接驱动终端。
		fmt.Fprintf(stderr, "nspark-dev: 未知子命令 %q\n\n", args[0])
		printRootUsage(stderr)
		return exitUsage
	}
}

// printRootUsage 输出顶层用法说明。
func printRootUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev <命令> [参数]

命令:
  create         创建 NSpark 插件项目，可按权限选择示例，默认不申请能力
  run            直接运行本地项目，可指定界面入口，支持热更新，不授予能力
  pack           编译 TSX 项目并打包为 .nspp，不执行、不联网
  preview        编译项目并打开独立热预览窗，不安装、不改版本
  logs           读取 run 和 preview 写入 .nsgo/preview.log 的末尾日志
  resources      列出将打包的资源，不编译、不写包
  types          生成 TSX 类型声明与 tsconfig.json，供编辑器使用
  check          校验本地 .nspp 插件包，不安装、不执行、不联网
  test-install   在隔离临时目录演练安装和可选更新，不执行、不联网
  catalog-check  校验官方插件目录 JSON，不联网、不安装
  help           显示本帮助

使用 "nspark-dev <命令> -h" 查看对应命令的完整选项。
`)
}

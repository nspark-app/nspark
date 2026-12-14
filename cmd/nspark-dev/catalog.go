package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// catalogCheckMaxBytes 是本地目录文件读取上限，与客户端目录响应保持同一数量级。
const catalogCheckMaxBytes = 4 << 20

// runCatalogCheck 校验一份本地官方目录 JSON；不联网、不安装、不执行插件。
func runCatalogCheck(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if ctx == nil {
		ctx = context.Background()
	}
	fs := flag.NewFlagSet("catalog-check", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fail := func(message string) int {
		fmt.Fprintf(stderr, "nspark-dev catalog-check: %s\n\n", sanitizeTerminal(message))
		printCatalogCheckUsage(stderr)

		return exitUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printCatalogCheckUsage(stdout)

			return exitOK
		}

		return fail(err.Error())
	}
	if fs.NArg() != 1 {
		return fail(fmt.Sprintf("需要且只能提供一个目录文件，实际收到 %d 个参数", fs.NArg()))
	}
	file, err := os.Open(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "nspark-dev catalog-check: %s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, catalogCheckMaxBytes+1))
	if err != nil {
		fmt.Fprintf(stderr, "nspark-dev catalog-check: 读取失败：%s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}
	if len(data) > catalogCheckMaxBytes {
		fmt.Fprintf(stderr, "nspark-dev catalog-check: 文件超过 %d 字节上限\n", catalogCheckMaxBytes)

		return exitFailure
	}
	catalog, err := market.ParseCatalog(data)
	if err != nil {
		fmt.Fprintf(stderr, "nspark-dev catalog-check: %s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}
	fmt.Fprintf(stdout, "目录有效：%d 个插件\n", len(catalog.Plugins))

	return exitOK
}

// printCatalogCheckUsage 输出 catalog-check 子命令用法。
func printCatalogCheckUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev catalog-check <目录文件>

校验官方目录 JSON 的结构、字段边界、发布仓库和插件 ID 唯一性。
官方包必须来自 nspark-app/plugins 的 Releases。此命令仅做本地校验。
退出码:
  0  目录有效
  1  读取或校验失败
  2  参数或用法错误
`)
}

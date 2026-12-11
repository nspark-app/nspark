package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// runResources 列出项目将要打包的资源，不编译、不写包、不执行代码。
func runResources(_ context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("resources", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	source := fs.String("source", project.DefaultSource, "项目根内的源入口")
	var resources stringList
	fs.Var(&resources, "resource", "显式资源根（可重复）")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printResourcesUsage(stdout)

			return exitOK
		}
		fmt.Fprintf(stderr, "nspark-dev resources: %s\n\n", sanitizeTerminal(err.Error()))
		printResourcesUsage(stderr)

		return exitUsage
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		fmt.Fprintln(stderr, "nspark-dev resources: 需要且只能提供一个项目目录")
		printResourcesUsage(stderr)

		return exitUsage
	}

	_, infos, err := project.InspectResources(context.Background(), fs.Arg(0), project.PackOptions{
		Source: *source, Resources: resources,
		Policy: newDevPolicy(project.SupportedHostAPIVersion, project.SupportedNSGoVersion, nil),
	})
	if err != nil {
		fmt.Fprintf(stderr, "nspark-dev resources: %s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}
	fmt.Fprintf(stdout, "将打包 %d 个成员：\n", len(infos))
	fmt.Fprint(stdout, project.FormatResourceList(infos))

	return exitOK
}

// printResourcesUsage 输出 resources 子命令用法。
func printResourcesUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev resources [选项] <项目目录>

列出 pack 将写入 .nspp 的成员，不编译 TSX、不写包、不执行代码、不联网。

选项:
  -source string    项目根内的源入口（默认 src/main.tsx）
  -resource value   显式资源根，可重复
`)
}

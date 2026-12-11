package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"strings"

	"github.com/nsgo-dev/nsgo/core"

	pluginpreview "github.com/nspark-dev/nspark/internal/plugin/preview"
	"github.com/nspark-dev/nspark/internal/plugin/project"
)

const (
	previewDefaultWidth  = 860
	previewDefaultHeight = 640
	previewMaxSize       = 4096
)

// previewOptions 是 preview 子命令解析后的输入。
type previewOptions struct {
	directory string
	source    string
	width     int
	height    int
	theme     string
	material  string
}

// previewFunc 与 preview.Run 的调用形状一致，便于测试注入桩。
type previewFunc func(context.Context, pluginpreview.Options) error

// runPreview 使用正式热预览实现。
func runPreview(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runPreviewWith(ctx, args, pluginpreview.Run, stdout, stderr)
}

// runPreviewWith 解析参数并启动独立预览窗，返回进程退出码。
func runPreviewWith(
	ctx context.Context,
	args []string,
	run previewFunc,
	stdout, stderr io.Writer,
) int {
	opts, err := parsePreviewFlags(args, stdout, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}

		return exitUsage
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if run == nil {
		fmt.Fprintln(stderr, "nspark-dev preview: 预览入口不可用")

		return exitFailure
	}

	// 预览日志同时写入 stderr 与项目内 .nsgo/preview.log，供 `nspark-dev logs` 查看。
	logWriter, closeLog := previewLogWriter(opts.directory, stderr)
	defer closeLog()
	err = run(ctx, pluginpreview.Options{
		Directory: opts.directory,
		Source:    opts.source,
		Width:     core.Points(opts.width),
		Height:    core.Points(opts.height),
		Theme:     opts.theme,
		Material:  opts.material,
		Logger:    log.New(logWriter, "nspark-dev preview: ", 0),
	})
	if err != nil {
		// Ctrl+C 是预览的正常结束方式。
		if errors.Is(err, context.Canceled) {
			return exitOK
		}
		fmt.Fprintf(stderr, "nspark-dev preview: %s\n", sanitizeTerminal(err.Error()))

		return exitFailure
	}

	return exitOK
}

// parsePreviewFlags 校验 preview 的显式参数；参数无效时不打开窗口。
func parsePreviewFlags(args []string, stdout, stderr io.Writer) (previewOptions, error) {
	fs := flag.NewFlagSet("preview", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	source := fs.String("source", project.DefaultSource, "项目根内的源入口")
	width := fs.Int("width", previewDefaultWidth, "预览窗口内容宽度（points）")
	height := fs.Int("height", previewDefaultHeight, "预览窗口内容高度（points）")
	theme := fs.String("theme", "system", "预览主题：system、light 或 dark")
	material := fs.String("material", "", "窗口材质：none、mica、acrylic 或 tabbed；默认 Windows 云母")

	fail := func(message string) (previewOptions, error) {
		fmt.Fprintf(stderr, "nspark-dev preview: %s\n\n", sanitizeTerminal(message))
		printPreviewUsage(stderr)

		return previewOptions{}, errUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printPreviewUsage(stdout)

			return previewOptions{}, flag.ErrHelp
		}

		return fail(err.Error())
	}
	if fs.NArg() != 1 {
		return fail(fmt.Sprintf("需要且只能提供一个项目目录，实际收到 %d 个参数", fs.NArg()))
	}
	if strings.TrimSpace(fs.Arg(0)) == "" {
		return fail("项目目录不能为空")
	}
	if strings.TrimSpace(*source) == "" {
		return fail("-source 不能为空")
	}
	if *width <= 0 || *height <= 0 {
		return fail("-width 和 -height 必须是正数")
	}
	if *width > previewMaxSize || *height > previewMaxSize {
		return fail(fmt.Sprintf("-width 和 -height 不能超过 %d", previewMaxSize))
	}
	if *theme != "system" && *theme != "light" && *theme != "dark" {
		return fail("-theme 必须是 system、light 或 dark")
	}
	switch *material {
	case "", "none", "mica", "acrylic", "tabbed":
	default:
		return fail("-material 必须是 none、mica、acrylic 或 tabbed")
	}

	return previewOptions{
		directory: fs.Arg(0),
		source:    *source,
		width:     *width,
		height:    *height,
		theme:     *theme,
		material:  *material,
	}, nil
}

// printPreviewUsage 输出 preview 子命令用法。
func printPreviewUsage(w io.Writer) {
	fmt.Fprint(w, `用法: nspark-dev preview [选项] <项目目录>

编译项目并打开独立原生预览窗；保存项目内 TSX、清单或资源后自动热更新。
不安装、不写安装目录、不改插件版本，也不执行正式安装流程。
只支持 Host API 1、NSGo 0.5.0 且不声明能力的项目。

选项:
  -source path
        项目根内的源入口，默认 src/main.tsx
  -width n
        预览窗口内容宽度，默认 860 points
  -height n
        预览窗口内容高度，默认 640 points
  -theme name
        预览主题：system、light 或 dark，默认 system
  -material name
        窗口材质：none、mica、acrylic 或 tabbed
        默认 Windows 使用云母，其他平台无材质

退出码:
  0  预览窗口正常关闭或 Ctrl+C
  1  编译、读取或运行失败
  2  参数或用法错误
`)
}

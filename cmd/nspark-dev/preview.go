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
	entryCode string
	width     int
	height    int
	theme     string
	material  string
}

// previewFunc 与 preview.Run 的调用形状一致，便于测试注入桩。
type previewFunc func(context.Context, pluginpreview.Options) error

// runPreview 使用正式热预览实现。
func runPreview(ctx context.Context, command string, args []string, stdout, stderr io.Writer) int {
	return runPreviewWith(ctx, command, args, pluginpreview.Run, stdout, stderr)
}

// runPreviewWith 解析参数并启动独立预览窗，返回进程退出码。
func runPreviewWith(
	ctx context.Context,
	command string,
	args []string,
	run previewFunc,
	stdout, stderr io.Writer,
) int {
	opts, err := parsePreviewFlags(command, args, stdout, stderr)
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
		fmt.Fprintf(stderr, "nspark-dev %s: 预览入口不可用\n", command)

		return exitFailure
	}

	// 开发与预览日志同时写入 stderr 和项目内文件，供 `nspark-dev logs` 查看。
	logWriter, closeLog := previewLogWriter(opts.directory, stderr)
	defer closeLog()
	err = run(ctx, pluginpreview.Options{
		Development: command == "run",
		EntryCode:   opts.entryCode,
		Directory:   opts.directory,
		Source:      opts.source,
		Width:       core.Points(opts.width),
		Height:      core.Points(opts.height),
		Theme:       opts.theme,
		Material:    opts.material,
		Logger:      log.New(logWriter, "nspark-dev "+command+": ", 0),
	})
	if err != nil {
		// Ctrl+C 是预览的正常结束方式。
		if errors.Is(err, context.Canceled) {
			return exitOK
		}
		fmt.Fprintf(stderr, "nspark-dev %s: %s\n", command, sanitizeTerminal(err.Error()))

		return exitFailure
	}

	return exitOK
}

// parsePreviewFlags 校验 preview 的显式参数；参数无效时不打开窗口。
func parsePreviewFlags(command string, args []string, stdout, stderr io.Writer) (previewOptions, error) {
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}

	source := fs.String("source", project.DefaultSource, "项目根内的源入口")
	width := fs.Int("width", previewDefaultWidth, "预览窗口内容宽度（points）")
	height := fs.Int("height", previewDefaultHeight, "预览窗口内容高度（points）")
	theme := fs.String("theme", "system", "预览主题：system、light 或 dark")
	material := fs.String("material", "", "窗口材质：none、mica、acrylic 或 tabbed；默认 Windows 云母")
	var entryCode string
	if command == "run" {
		fs.Func("entry", "清单中的界面入口 code", func(value string) error {
			if entryCode != "" || strings.TrimSpace(value) == "" {
				return errors.New("只能指定一个非空界面入口")
			}
			entryCode = value
			return nil
		})
	}

	fail := func(message string) (previewOptions, error) {
		fmt.Fprintf(stderr, "nspark-dev %s: %s\n\n", command, sanitizeTerminal(message))
		printPreviewUsage(command, stderr)

		return previewOptions{}, errUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printPreviewUsage(command, stdout)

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
		entryCode: entryCode,
		directory: fs.Arg(0),
		source:    *source,
		width:     *width,
		height:    *height,
		theme:     *theme,
		material:  *material,
	}, nil
}

// printPreviewUsage 输出 preview 子命令用法。
func printPreviewUsage(command string, output io.Writer) {
	fmt.Fprintf(output, `用法: nspark-dev %s [选项] <项目目录>

编译项目并打开独立原生预览窗；保存项目内 TSX、清单或资源后自动热更新。
不安装、不写安装目录、不改插件版本，也不执行正式安装流程。
只支持 Host API 1、NSGo 0.5.0。仅运行可信的本地项目。
`, command)
	if command == "run" {
		fmt.Fprint(output, `允许声明宿主已支持的能力。开发模式不授予插件能力。

选项:
  -entry code
		选择普通文本界面入口并提供静态参数；不支持动态和无界面入口
`)
	} else {
		fmt.Fprint(output, "只支持不声明能力的项目。\n\n选项:\n")
	}
	fmt.Fprint(output, `  -source path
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

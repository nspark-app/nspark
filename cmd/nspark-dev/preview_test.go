package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/core"

	pluginpreview "github.com/nspark-dev/nspark/internal/plugin/preview"
	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// unexpectedPreview 返回拒绝被调用的桩，用于预期在参数校验阶段失败的用例。
func unexpectedPreview(t *testing.T) previewFunc {
	t.Helper()

	return func(context.Context, pluginpreview.Options) error {
		t.Fatal("无效参数不应启动预览")

		return nil
	}
}

// TestRunPreviewHelp 验证帮助可发现且退出 0。
func TestRunPreviewHelp(t *testing.T) {
	for _, option := range []string{"-h", "--help"} {
		t.Run(option, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"preview", option}, &stdout, &stderr)

			if code != exitOK {
				t.Fatalf("run(preview %s) = %d, want %d; stderr: %q", option, code, exitOK, stderr.String())
			}
			combined := stdout.String() + stderr.String()
			for _, want := range []string{"-source", "-width", "-height", "-theme", "-material", "Host API 1", "NSGo 0.5.0", "退出码"} {
				if !strings.Contains(combined, want) {
					t.Fatalf("帮助缺少 %q: %q", want, combined)
				}
			}
		})
	}
}

// TestRunPreviewUsageErrors 验证参数与用法错误统一退出 2，且不启动预览。
func TestRunPreviewUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "缺少项目目录", args: nil},
		{name: "空项目目录", args: []string{" "}},
		{name: "空 source", args: []string{"-source", "", "project"}},
		{name: "零宽度", args: []string{"-width", "0", "project"}},
		{name: "负高度", args: []string{"-height", "-1", "project"}},
		{name: "宽度过大", args: []string{"-width", "4097", "project"}},
		{name: "未知主题", args: []string{"-theme", "sepia", "project"}},
		{name: "未知材质", args: []string{"-material", "glass", "project"}},
		{name: "多个目录参数", args: []string{"a", "b"}},
		{name: "未知选项", args: []string{"-unknown"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runPreviewWith(context.Background(), "preview", tt.args, unexpectedPreview(t), &stdout, &stderr)

			if code != exitUsage {
				t.Fatalf("runPreviewWith(%v) = %d, want %d; stderr: %q", tt.args, code, exitUsage, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("用法错误不应写 stdout: %q", stdout.String())
			}
			if stderr.Len() == 0 {
				t.Fatal("用法错误必须向 stderr 输出说明")
			}
		})
	}
}

// TestParsePreviewFlagsDefaults 验证默认源入口与窗口尺寸。
func TestParsePreviewFlagsDefaults(t *testing.T) {
	var stdout, stderr bytes.Buffer
	opts, err := parsePreviewFlags("preview", []string{"project"}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("parsePreviewFlags() error = %v; stderr: %q", err, stderr.String())
	}
	if opts.directory != "project" || opts.source != project.DefaultSource {
		t.Fatalf("unexpected parsed options: %+v", opts)
	}
	if opts.width != previewDefaultWidth || opts.height != previewDefaultHeight {
		t.Fatalf("unexpected default size: %+v", opts)
	}
	if opts.theme != "system" || opts.material != "" {
		t.Fatalf("unexpected default appearance: %+v", opts)
	}
}

// TestRunPreviewSuccess 验证参数传入预览入口并返回 0。
func TestRunPreviewSuccess(t *testing.T) {
	var got pluginpreview.Options
	run := func(_ context.Context, opts pluginpreview.Options) error {
		got = opts

		return nil
	}

	var stdout, stderr bytes.Buffer
	code := runPreviewWith(context.Background(), "preview", []string{
		"-source", "src/App.tsx", "-width", "900", "-height", "700",
		"-theme", "dark", "-material", "acrylic", "project",
	}, run, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("runPreviewWith() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
	if got.Directory != "project" || got.Source != "src/App.tsx" {
		t.Fatalf("preview options = %+v", got)
	}
	if got.Width != core.Points(900) || got.Height != core.Points(700) {
		t.Fatalf("preview size = %vx%v", got.Width, got.Height)
	}
	if got.Theme != "dark" || got.Material != "acrylic" {
		t.Fatalf("preview appearance = %+v", got)
	}
	if got.Logger == nil {
		t.Fatal("preview logger is nil")
	}
}

// TestRunPreviewCancelIsSuccess 验证 Ctrl+C 取消按正常结束处理。
func TestRunPreviewCancelIsSuccess(t *testing.T) {
	run := func(context.Context, pluginpreview.Options) error {
		return context.Canceled
	}

	var stdout, stderr bytes.Buffer
	code := runPreviewWith(context.Background(), "preview", []string{"project"}, run, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("runPreviewWith() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
}

// TestRunPreviewFailure 验证运行失败返回 1 并输出错误。
func TestRunPreviewFailure(t *testing.T) {
	run := func(context.Context, pluginpreview.Options) error {
		return errors.New("boom")
	}

	var stdout, stderr bytes.Buffer
	code := runPreviewWith(context.Background(), "preview", []string{"project"}, run, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runPreviewWith() = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(stderr.String(), "boom") {
		t.Fatalf("stderr = %q, want error text", stderr.String())
	}
}

// TestRunPreviewNilRunner 验证缺少预览入口时明确失败。
func TestRunPreviewNilRunner(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runPreviewWith(context.Background(), "preview", []string{"project"}, nil, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runPreviewWith() = %d, want %d", code, exitFailure)
	}
}

func TestRunDevelopmentCommand(test *testing.T) {
	var output, diagnostics bytes.Buffer
	if code := run(test.Context(), []string{"run", "-h"}, &output, &diagnostics); code != exitOK ||
		!strings.Contains(output.String(), "nspark-dev run") || !strings.Contains(output.String(), "-entry") {
		test.Fatalf("run 帮助不可用，退出码 %d，输出 %q", code, output.String())
	}
	for _, args := range [][]string{
		{"run"}, {"run", "-entry", "", "project"}, {"run", "-entry", "a", "-entry", "b", "project"},
		{"preview", "-entry", "example", "project"}, {"run", "-capability", "network", "project"},
	} {
		if code := run(test.Context(), args, &output, &diagnostics); code != exitUsage {
			test.Fatalf("%v 退出码 %d", args, code)
		}
	}
	directory := test.TempDir()
	called := false
	launch := func(_ context.Context, options pluginpreview.Options) error {
		called = true
		if !options.Development || options.EntryCode != "example" || options.Directory != directory ||
			options.Logger.Prefix() != "nspark-dev run: " {
			test.Fatal("run 没有传递开发模式、入口、目录或日志前缀")
		}
		return context.Canceled
	}
	code := runPreviewWith(test.Context(), "run", []string{"-entry", "example", directory}, launch, &output, &diagnostics)
	if !called || code != exitOK {
		test.Fatalf("调用开发窗口 = %v，退出码 = %d", called, code)
	}
}

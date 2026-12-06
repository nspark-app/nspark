package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// unexpectedPack 返回拒绝被调用的桩，用于预期在参数校验阶段失败的用例。
func unexpectedPack(t *testing.T) packProjectFunc {
	t.Helper()

	return func(context.Context, string, string, project.PackOptions) (manifest.Manifest, error) {
		t.Fatal("无效参数不应调用 project.Pack")

		return manifest.Manifest{}, nil
	}
}

// TestRunPackHelp 验证帮助可发现且退出 0。
func TestRunPackHelp(t *testing.T) {
	for _, option := range []string{"-h", "--help"} {
		t.Run(option, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"pack", option}, &stdout, &stderr)

			if code != exitOK {
				t.Fatalf("run(pack %s) = %d, want %d; stderr: %q", option, code, exitOK, stderr.String())
			}
			combined := stdout.String() + stderr.String()
			for _, want := range []string{"-host-api", "-nsgo", "-output", "-source", "-resource", "-capability", "退出码"} {
				if !strings.Contains(combined, want) {
					t.Fatalf("帮助缺少 %q: %q", want, combined)
				}
			}
		})
	}
}

// TestRunPackUsageErrors 验证参数与用法错误统一退出 2，且不调用打包流程。
func TestRunPackUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "缺少项目目录", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark"}},
		{name: "空项目目录", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", " "}},
		{name: "缺少 host-api", args: []string{"-nsgo", "0.5.0", "-output", "out.nspark", "project"}},
		{name: "host-api 为 0", args: []string{"-host-api", "0", "-nsgo", "0.5.0", "-output", "out.nspark", "project"}},
		{name: "缺少 nsgo", args: []string{"-host-api", "1", "-output", "out.nspark", "project"}},
		{name: "错误 nsgo 版本", args: []string{"-host-api", "1", "-nsgo", "0.4.0", "-output", "out.nspark", "project"}},
		{name: "缺少 output", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "project"}},
		{name: "空 source", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-source", "", "-output", "out.nspark", "project"}},
		{name: "空 resource", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", "-resource", "", "project"}},
		{name: "空 capability", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", "-capability", "", "project"}},
		{name: "多个目录参数", args: []string{"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", "a", "b"}},
		{name: "未知选项", args: []string{"-unknown"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runPackWith(context.Background(), tt.args, unexpectedPack(t), &stdout, &stderr)

			if code != exitUsage {
				t.Fatalf("runPackWith(%v) = %d, want %d; stderr: %q", tt.args, code, exitUsage, stderr.String())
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

// TestParsePackFlagsDefaults 验证默认源入口与空支持集。
func TestParsePackFlagsDefaults(t *testing.T) {
	var stdout, stderr bytes.Buffer
	opts, err := parsePackFlags([]string{
		"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", "project",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("parsePackFlags() error = %v; stderr: %q", err, stderr.String())
	}
	if opts.directory != "project" || opts.output != "out.nspark" || opts.source != project.DefaultSource ||
		opts.hostAPIVersion != 1 || opts.nsgoVersion != "0.5.0" {
		t.Fatalf("unexpected parsed options: %+v", opts)
	}
	if len(opts.capabilities) != 0 || len(opts.resources) != 0 {
		t.Fatalf("默认支持集与资源应为空: %+v", opts)
	}
}

// TestParsePackFlagsRepeated 验证可重复参数保持输入顺序。
func TestParsePackFlagsRepeated(t *testing.T) {
	var stdout, stderr bytes.Buffer
	opts, err := parsePackFlags([]string{
		"-host-api", "3", "-nsgo", "0.5.0", "-output", "out.nspark",
		"-resource", "assets", "-resource", "bin/tool.exe",
		"-capability", "clipboard.read", "-capability", "network", "project",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("parsePackFlags() error = %v; stderr: %q", err, stderr.String())
	}
	if !slices.Equal(opts.resources, []string{"assets", "bin/tool.exe"}) {
		t.Fatalf("resources = %v", opts.resources)
	}
	if !slices.Equal(opts.capabilities, []string{"clipboard.read", "network"}) {
		t.Fatalf("capabilities = %v", opts.capabilities)
	}
}

// TestParsePackFlagsAllowsRepeatedValues 验证相同值可重复出现并保持输入顺序。
//
// 合同只要求 -resource 可重复；资源与能力的去重/集合语义由项目层处理，
// CLI 不额外限制相同值。
func TestParsePackFlagsAllowsRepeatedValues(t *testing.T) {
	var stdout, stderr bytes.Buffer
	opts, err := parsePackFlags([]string{
		"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark",
		"-resource", "assets", "-resource", "assets",
		"-capability", "network", "-capability", "network", "project",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("parsePackFlags() error = %v; stderr: %q", err, stderr.String())
	}
	if !slices.Equal(opts.resources, []string{"assets", "assets"}) {
		t.Fatalf("resources = %v, want repeated values preserved", opts.resources)
	}
	if !slices.Equal(opts.capabilities, []string{"network", "network"}) {
		t.Fatalf("capabilities = %v, want repeated values preserved", opts.capabilities)
	}
}

// TestRunPackSuccessAndDeadline 验证两分钟期限、显式策略与释放后输出。
func TestRunPackSuccessAndDeadline(t *testing.T) {
	var gotDirectory, gotOutput string
	var gotOptions project.PackOptions
	pack := func(ctx context.Context, directory, output string, options project.PackOptions) (manifest.Manifest, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("Pack 未收到明确期限")
		}
		if remaining := time.Until(deadline); remaining <= 0 || remaining > packTimeout ||
			remaining < packTimeout-30*time.Second {
			t.Fatalf("期限剩余 = %v, want 约 %v", remaining, packTimeout)
		}
		gotDirectory, gotOutput, gotOptions = directory, output, options

		return manifest.Manifest{ID: "dev.example.pack", Version: "0.2.0"}, nil
	}

	var stdout, stderr bytes.Buffer
	code := runPackWith(context.Background(), []string{
		"-host-api", "3", "-nsgo", "0.5.0", "-output", "out.nspark",
		"-source", "src/custom.tsx",
		"-resource", "assets", "-resource", "bin/tool.exe",
		"-capability", "clipboard.read", "-capability", "network", "project",
	}, pack, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("runPackWith() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
	if gotDirectory != "project" || gotOutput != "out.nspark" || gotOptions.Source != "src/custom.tsx" {
		t.Fatalf("unexpected pack call: directory=%q output=%q source=%q", gotDirectory, gotOutput, gotOptions.Source)
	}
	if !slices.Equal(gotOptions.Resources, []string{"assets", "bin/tool.exe"}) {
		t.Fatalf("resources = %v", gotOptions.Resources)
	}
	if gotOptions.Policy.Host.APIVersion != 3 || gotOptions.Policy.Host.NSGoVersion != "0.5.0" ||
		!slices.Equal(gotOptions.Policy.Host.Capabilities, []string{"clipboard.read", "network"}) {
		t.Fatalf("unexpected host policy: %+v", gotOptions.Policy.Host)
	}
	if gotOptions.Policy.Limits.Entries <= 0 || gotOptions.Policy.ManifestBytes <= 0 {
		t.Fatalf("打包限额未显式提供: %+v", gotOptions.Policy)
	}
	if !strings.Contains(stdout.String(), "已打包插件包") || !strings.Contains(stdout.String(), "out.nspark") ||
		!strings.Contains(stdout.String(), "dev.example.pack") {
		t.Fatalf("stdout = %q, want packaging confirmation", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

// TestRunPackCancellation 验证根 context 取消在打包前生效。
func TestRunPackCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	pack := func(ctx context.Context, _, _ string, _ project.PackOptions) (manifest.Manifest, error) {
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("Pack ctx.Err() = %v, want context.Canceled", ctx.Err())
		}

		return manifest.Manifest{}, ctx.Err()
	}

	var stdout, stderr bytes.Buffer
	code := runPackWith(ctx, []string{
		"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", "project",
	}, pack, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runPackWith() = %d, want %d", code, exitFailure)
	}
	if stdout.Len() != 0 {
		t.Fatalf("取消不应写 stdout: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "context canceled") {
		t.Fatalf("stderr = %q, want cancellation", stderr.String())
	}
}

// TestRunPackInputErrorExitFailure 验证项目输入错误返回 1 而不是用法错误。
func TestRunPackInputErrorExitFailure(t *testing.T) {
	pack := func(context.Context, string, string, project.PackOptions) (manifest.Manifest, error) {
		return manifest.Manifest{}, fmt.Errorf("%w: missing manifest", project.ErrUnsupportedManifest)
	}

	var stdout, stderr bytes.Buffer
	code := runPackWith(context.Background(), []string{
		"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", "project",
	}, pack, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runPackWith() = %d, want %d; stderr: %q", code, exitFailure, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("失败不应写 stdout: %q", stdout.String())
	}
}

// TestRunPackWriterFailure 验证成功信息写入失败时说明包可能已生成。
func TestRunPackWriterFailure(t *testing.T) {
	pack := func(context.Context, string, string, project.PackOptions) (manifest.Manifest, error) {
		return manifest.Manifest{ID: "dev.example.pack", Version: "0.2.0"}, nil
	}

	var stderr bytes.Buffer
	code := runPackWith(context.Background(), []string{
		"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", "project",
	}, pack, failingWriter{}, &stderr)
	if code != exitFailure {
		t.Fatalf("runPackWith() = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(stderr.String(), "可能已经生成") {
		t.Fatalf("stderr = %q, want side-effect notice", stderr.String())
	}
}

// TestRunPackSanitizesError 验证错误中的控制字符被转义。
func TestRunPackSanitizesError(t *testing.T) {
	pack := func(context.Context, string, string, project.PackOptions) (manifest.Manifest, error) {
		return manifest.Manifest{}, errors.New("bad \x1b[31mred")
	}

	var stdout, stderr bytes.Buffer
	code := runPackWith(context.Background(), []string{
		"-host-api", "1", "-nsgo", "0.5.0", "-output", "out.nspark", "project",
	}, pack, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runPackWith() = %d, want %d", code, exitFailure)
	}
	if strings.ContainsRune(stderr.String(), '\x1b') {
		t.Fatalf("stderr contains raw escape: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), `\u001b`) {
		t.Fatalf("stderr = %q, want escaped control character", stderr.String())
	}
}

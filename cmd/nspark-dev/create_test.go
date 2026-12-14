package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// unexpectedCreate 返回拒绝被调用的桩，用于预期在参数校验阶段失败的用例。
func unexpectedCreate(t *testing.T) createProjectFunc {
	t.Helper()

	return func(context.Context, string, project.CreateOptions) (manifest.Manifest, error) {
		t.Fatal("无效参数不应调用 project.Create")

		return manifest.Manifest{}, nil
	}
}

// TestRunCreateHelp 验证帮助可发现且退出 0。
func TestRunCreateHelp(t *testing.T) {
	for _, option := range []string{"-h", "--help"} {
		t.Run(option, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"create", option}, &stdout, &stderr)

			if code != exitOK {
				t.Fatalf("run(create %s) = %d, want %d; stderr: %q", option, code, exitOK, stderr.String())
			}
			combined := stdout.String() + stderr.String()
			for _, want := range []string{
				"-id", "-name", "-version", "-category", "其他工具", "32 个 Unicode 字符",
				"-host-api", "-nsgo", "退出码", "-example", "storage", "resource", "file-read", "file-write", "network", "open-url", "window", "background",
			} {
				if !strings.Contains(combined, want) {
					t.Fatalf("帮助缺少 %q: %q", want, combined)
				}
			}
		})
	}
}

func TestCreateRejectsInvalidExample(t *testing.T) {
	for _, test := range []struct{ name, example, api string }{
		{"unknown", "../../other", "1"},
		{"empty", "", "1"},
		{"unsupported API", "storage", "2"},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := filepath.Join(t.TempDir(), "example")
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{
				"create", "-id", "dev.example.cli", "-name", "测试", "-host-api", test.api,
				"-nsgo", "0.5.0", "-example", test.example, directory,
			}, &stdout, &stderr)
			if code != exitUsage || stdout.Len() != 0 || stderr.Len() == 0 {
				t.Fatalf("invalid example: code=%d, stdout=%q, stderr=%q", code, stdout.String(), stderr.String())
			}
			if _, err := os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid example created directory: %v", err)
			}
		})
	}
}

// TestRunCreateUsageErrors 验证参数与用法错误统一退出 2，且不调用创建流程。
func TestRunCreateUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "缺少目标目录", args: []string{"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0"}},
		{name: "缺少 id", args: []string{"-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", "minimal"}},
		{name: "缺少 name", args: []string{"-id", "dev.example.cli", "-host-api", "1", "-nsgo", "0.5.0", "minimal"}},
		{name: "缺少 host-api", args: []string{"-id", "dev.example.cli", "-name", "示例", "-nsgo", "0.5.0", "minimal"}},
		{name: "host-api 为 0", args: []string{"-id", "dev.example.cli", "-name", "示例", "-host-api", "0", "-nsgo", "0.5.0", "minimal"}},
		{name: "缺少 nsgo", args: []string{"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "minimal"}},
		{name: "错误 nsgo 版本", args: []string{"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.4.0", "minimal"}},
		{name: "多个目录参数", args: []string{"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", "a", "b"}},
		{name: "空版本", args: []string{"-id", "dev.example.cli", "-name", "示例", "-version", "", "-host-api", "1", "-nsgo", "0.5.0", "minimal"}},
		{name: "空目录", args: []string{"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", " "}},
		{name: "未知选项", args: []string{"-unknown"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runCreateWith(context.Background(), tt.args, unexpectedCreate(t), &stdout, &stderr)

			if code != exitUsage {
				t.Fatalf("runCreateWith(%v) = %d, want %d; stderr: %q", tt.args, code, exitUsage, stderr.String())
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

// TestParseCreateFlagsDefaults 验证版本、分类默认值与显式参数解析。
func TestParseCreateFlagsDefaults(t *testing.T) {
	var stdout, stderr bytes.Buffer
	opts, err := parseCreateFlags([]string{
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "2", "-nsgo", "0.5.0", "minimal",
	}, &stdout, &stderr)
	if err != nil {
		t.Fatalf("parseCreateFlags() error = %v; stderr: %q", err, stderr.String())
	}
	if opts.directory != "minimal" || opts.id != "dev.example.cli" || opts.name != "示例" ||
		opts.version != defaultPluginVersion || opts.category != "其他工具" ||
		opts.hostAPIVersion != 2 || opts.nsgoVersion != "0.5.0" {
		t.Fatalf("unexpected parsed options: %+v", opts)
	}
}

// TestRunCreateSuccessAndDeadline 验证参数传递、明确期限与释放后输出。
func TestRunCreateSuccessAndDeadline(t *testing.T) {
	var gotDirectory string
	var gotOptions project.CreateOptions
	create := func(ctx context.Context, directory string, options project.CreateOptions) (manifest.Manifest, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			t.Fatal("Create 未收到明确期限")
		}
		if remaining := time.Until(deadline); remaining <= 0 || remaining > createTimeout {
			t.Fatalf("期限剩余 = %v, want (0, %v]", remaining, createTimeout)
		}
		gotDirectory, gotOptions = directory, options

		return manifest.Manifest{ID: options.ID, Version: options.Version}, nil
	}

	var stdout, stderr bytes.Buffer
	code := runCreateWith(context.Background(), []string{
		"-id", "dev.example.cli", "-name", "示例", "-version", "1.2.3", "-category", "开发工具",
		"-host-api", "2", "-nsgo", "0.5.0", "minimal",
	}, create, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("runCreateWith() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
	if gotDirectory != "minimal" || gotOptions.ID != "dev.example.cli" || gotOptions.Name != "示例" ||
		gotOptions.Version != "1.2.3" || gotOptions.Category != "开发工具" || gotOptions.HostAPIVersion != 2 ||
		gotOptions.NSGoVersion != "0.5.0" {
		t.Fatalf("unexpected create call: directory=%q options=%+v", gotDirectory, gotOptions)
	}
	if !strings.Contains(stdout.String(), "已创建插件项目") || !strings.Contains(stdout.String(), "minimal") {
		t.Fatalf("stdout = %q, want creation confirmation", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

// TestRunCreateCategory 验证 CLI 默认分类、显式空值、自定义值及 schema 错误退出码。
func TestRunCreateCategory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		want     string
		wantCode int
	}{
		{name: "default", want: "其他工具", wantCode: exitOK},
		{name: "empty", args: []string{"-category", ""}, wantCode: exitOK},
		{name: "custom", args: []string{"-category", "我的专属分类"}, want: "我的专属分类", wantCode: exitOK},
		{name: "32 unicode characters", args: []string{"-category", strings.Repeat("𠮷", 32)},
			want: strings.Repeat("𠮷", 32), wantCode: exitOK},
		{name: "33 unicode characters", args: []string{"-category", strings.Repeat("𠮷", 33)}, wantCode: exitUsage},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "minimal")
			args := []string{"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0"}
			args = append(args, tt.args...)
			args = append(args, dir)
			var stdout, stderr bytes.Buffer
			code := runCreateWith(t.Context(), args, project.Create, &stdout, &stderr)
			if code != tt.wantCode {
				t.Fatalf("runCreateWith() = %d, want %d; stderr: %q", code, tt.wantCode, stderr.String())
			}
			if tt.wantCode != exitOK {
				if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("invalid category created directory: %v", err)
				}
				if stdout.Len() != 0 || !strings.Contains(stderr.String(), "category") {
					t.Fatalf("invalid category output = %q / %q", stdout.String(), stderr.String())
				}
				return
			}

			data, err := os.ReadFile(filepath.Join(dir, manifest.Filename))
			if err != nil {
				t.Fatalf("ReadFile(manifest) error = %v", err)
			}
			m, err := manifest.Parse(data)
			if err != nil {
				t.Fatalf("Parse(manifest) error = %v", err)
			}
			if m.Category != tt.want {
				t.Fatalf("created category = %q, want %q", m.Category, tt.want)
			}
		})
	}
}

// TestRunCreateGeneratesEditorTypes 验证创建成功后同步 TypeScript 类型声明。
func TestRunCreateGeneratesEditorTypes(t *testing.T) {
	create := func(context.Context, string, project.CreateOptions) (manifest.Manifest, error) {
		return manifest.Manifest{ID: "dev.example.cli", Version: "0.1.0"}, nil
	}
	var synced string
	sync := func(directory string) (bool, error) {
		synced = directory

		return false, nil
	}

	var stdout, stderr bytes.Buffer
	code := runCreateConfigured(context.Background(), []string{
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", "minimal",
	}, create, sync, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("runCreateConfigured() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
	if synced != "minimal" {
		t.Fatalf("synced directory = %q", synced)
	}
	if !strings.Contains(stdout.String(), ".nsgo") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

// TestRunCreateReportsTypeFailure 验证类型生成失败时说明项目副作用。
func TestRunCreateReportsTypeFailure(t *testing.T) {
	create := func(context.Context, string, project.CreateOptions) (manifest.Manifest, error) {
		return manifest.Manifest{ID: "dev.example.cli", Version: "0.1.0"}, nil
	}
	sync := func(string) (bool, error) { return false, errors.New("disk full") }

	var stdout, stderr bytes.Buffer
	code := runCreateConfigured(context.Background(), []string{
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", "minimal",
	}, create, sync, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runCreateConfigured() = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(stderr.String(), "项目已创建") || !strings.Contains(stderr.String(), "nspark-dev types") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

// TestRunCreateCancellation 验证根 context 取消在创建前生效。
func TestRunCreateCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	create := func(ctx context.Context, _ string, _ project.CreateOptions) (manifest.Manifest, error) {
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("Create ctx.Err() = %v, want context.Canceled", ctx.Err())
		}

		return manifest.Manifest{}, ctx.Err()
	}

	var stdout, stderr bytes.Buffer
	code := runCreateWith(ctx, []string{
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", "minimal",
	}, create, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runCreateWith() = %d, want %d", code, exitFailure)
	}
	if stdout.Len() != 0 {
		t.Fatalf("取消不应写 stdout: %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "context canceled") {
		t.Fatalf("stderr = %q, want cancellation", stderr.String())
	}
}

// TestRunCreateInvalidOptionsExitUsage 验证清单参数错误映射为用法退出码。
func TestRunCreateInvalidOptionsExitUsage(t *testing.T) {
	create := func(context.Context, string, project.CreateOptions) (manifest.Manifest, error) {
		return manifest.Manifest{}, fmt.Errorf("%w: bad version", project.ErrInvalidOptions)
	}

	var stdout, stderr bytes.Buffer
	code := runCreateWith(context.Background(), []string{
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", "minimal",
	}, create, &stdout, &stderr)
	if code != exitUsage {
		t.Fatalf("runCreateWith() = %d, want %d; stderr: %q", code, exitUsage, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("参数错误不应写 stdout: %q", stdout.String())
	}
}

// TestRunCreateWriterFailure 验证成功信息写入失败时说明项目可能已创建。
func TestRunCreateWriterFailure(t *testing.T) {
	create := func(_ context.Context, _ string, options project.CreateOptions) (manifest.Manifest, error) {
		return manifest.Manifest{ID: options.ID}, nil
	}

	var stderr bytes.Buffer
	code := runCreateWith(context.Background(), []string{
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", "minimal",
	}, create, failingWriter{}, &stderr)
	if code != exitFailure {
		t.Fatalf("runCreateWith() = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(stderr.String(), "可能已经创建") {
		t.Fatalf("stderr = %q, want side-effect notice", stderr.String())
	}
}

// TestRunCreateSanitizesError 验证控制字符不会直接驱动终端。
func TestRunCreateSanitizesError(t *testing.T) {
	create := func(context.Context, string, project.CreateOptions) (manifest.Manifest, error) {
		return manifest.Manifest{}, errors.New("bad \x1b[31mred")
	}

	var stdout, stderr bytes.Buffer
	code := runCreateWith(context.Background(), []string{
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", "minimal",
	}, create, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runCreateWith() = %d, want %d", code, exitFailure)
	}
	if strings.ContainsRune(stderr.String(), '\x1b') {
		t.Fatalf("stderr contains raw escape: %q", stderr.String())
	}
	if !strings.Contains(stderr.String(), `\u001b`) {
		t.Fatalf("stderr = %q, want escaped control character", stderr.String())
	}
}

// TestRunDispatchNewCommands 验证根分发已识别 create 与 pack。
func TestRunDispatchNewCommands(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout bool
	}{
		{name: "create 无参数返回用法错误", args: []string{"create"}, wantCode: exitUsage},
		{name: "pack 无参数返回用法错误", args: []string{"pack"}, wantCode: exitUsage},
		{name: "create 帮助", args: []string{"create", "-h"}, wantCode: exitOK, wantStdout: true},
		{name: "pack 帮助", args: []string{"pack", "--help"}, wantCode: exitOK, wantStdout: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), tt.args, &stdout, &stderr)

			if code != tt.wantCode {
				t.Fatalf("run(%v) = %d, want %d; stderr: %q", tt.args, code, tt.wantCode, stderr.String())
			}
			if strings.Contains(stderr.String(), "未知子命令") {
				t.Fatalf("run(%v) 未分发到新命令: %q", tt.args, stderr.String())
			}
			if tt.wantStdout && stdout.Len() == 0 {
				t.Fatalf("run(%v) 帮助未写 stdout", tt.args)
			}
		})
	}
}

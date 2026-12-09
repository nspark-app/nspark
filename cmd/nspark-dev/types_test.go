package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// unexpectedTypesSync 返回拒绝被调用的桩，用于预期在参数校验阶段失败的用例。
func unexpectedTypesSync(t *testing.T) syncTypesFunc {
	t.Helper()

	return func(string) (bool, error) {
		t.Fatal("无效参数不应生成类型声明")

		return false, nil
	}
}

// TestRunTypesHelp 验证帮助可发现且退出 0。
func TestRunTypesHelp(t *testing.T) {
	for _, option := range []string{"-h", "--help"} {
		t.Run(option, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"types", option}, &stdout, &stderr)

			if code != exitOK {
				t.Fatalf("run(types %s) = %d, want %d; stderr: %q", option, code, exitOK, stderr.String())
			}
			combined := stdout.String() + stderr.String()
			for _, want := range []string{".nsgo/types", "tsconfig.json", "GoLand", "退出码"} {
				if !strings.Contains(combined, want) {
					t.Fatalf("帮助缺少 %q: %q", want, combined)
				}
			}
		})
	}
}

// TestRunTypesUsageErrors 验证参数与用法错误统一退出 2。
func TestRunTypesUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "缺少项目目录"},
		{name: "空项目目录", args: []string{" "}},
		{name: "多个目录参数", args: []string{"a", "b"}},
		{name: "未知选项", args: []string{"-unknown"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := runTypesWith(context.Background(), tt.args, unexpectedTypesSync(t), &stdout, &stderr)

			if code != exitUsage {
				t.Fatalf("runTypesWith(%v) = %d, want %d; stderr: %q", tt.args, code, exitUsage, stderr.String())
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

// TestRunTypesSuccess 验证目录传入生成流程并报告文件位置。
func TestRunTypesSuccess(t *testing.T) {
	var got string
	sync := func(directory string) (bool, error) {
		got = directory

		return true, nil
	}

	var stdout, stderr bytes.Buffer
	code := runTypesWith(context.Background(), []string{"minimal"}, sync, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("runTypesWith() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
	if got != "minimal" {
		t.Fatalf("directory = %q", got)
	}
	if !strings.Contains(stdout.String(), ".nsgo") || !strings.Contains(stdout.String(), "tsconfig.json") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

// TestRunTypesFailure 验证写入失败返回 1。
func TestRunTypesFailure(t *testing.T) {
	sync := func(string) (bool, error) { return false, errors.New("boom") }

	var stdout, stderr bytes.Buffer
	code := runTypesWith(context.Background(), []string{"minimal"}, sync, &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runTypesWith() = %d, want %d", code, exitFailure)
	}
	if !strings.Contains(stderr.String(), "boom") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

// TestRunTypesCanceled 验证预取消不会调用生成流程。
func TestRunTypesCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var stdout, stderr bytes.Buffer
	code := runTypesWith(ctx, []string{"minimal"}, unexpectedTypesSync(t), &stdout, &stderr)
	if code != exitFailure {
		t.Fatalf("runTypesWith() = %d, want %d", code, exitFailure)
	}
}

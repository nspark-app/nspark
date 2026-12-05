package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

// TestRunDispatch 验证顶层命令分发、帮助与用法错误的退出码。
func TestRunDispatch(t *testing.T) {
	tests := []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
	}{
		{
			name:     "无参数属于用法错误",
			args:     nil,
			wantCode: exitUsage,
		},
		{
			name:     "未知命令属于用法错误",
			args:     []string{"unknown"},
			wantCode: exitUsage,
		},
		{
			name:       "help 输出顶层帮助",
			args:       []string{"help"},
			wantCode:   exitOK,
			wantStdout: "check",
		},
		{
			name:       "-h 输出顶层帮助",
			args:       []string{"-h"},
			wantCode:   exitOK,
			wantStdout: "check",
		},
		{
			name:       "--help 输出顶层帮助",
			args:       []string{"--help"},
			wantCode:   exitOK,
			wantStdout: "check",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(context.Background(), tt.args, &stdout, &stderr)

			if got != tt.wantCode {
				t.Fatalf("run(%v) = %d, want %d; stderr: %q", tt.args, got, tt.wantCode, stderr.String())
			}
			if tt.wantStdout != "" && !strings.Contains(stdout.String(), tt.wantStdout) {
				t.Fatalf("stdout = %q, want substring %q", stdout.String(), tt.wantStdout)
			}
			if tt.wantCode == exitUsage && stderr.Len() == 0 {
				t.Fatal("用法错误必须向 stderr 输出说明")
			}
		})
	}
}

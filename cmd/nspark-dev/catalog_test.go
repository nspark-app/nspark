package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeCatalogFile 在临时目录写入一份目录文件并返回路径。
func writeCatalogFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestRunCatalogCheck(t *testing.T) {
	valid := `{
		"formatVersion": 1,
		"plugins": [{
			"id": "dev.example.nspark-playground",
			"name": "NSpark 插件测试台",
			"repository": "nspark-app/plugins",
			"release": {"tag": "v0.1.3", "asset": "nspark-plugin-example.nspark"},
			"version": "0.1.3",
			"updatedAt": "2026-12-09T12:01:31Z"
		}]
	}`
	for _, tc := range []struct {
		name       string
		args       []string
		wantCode   int
		wantStdout string
	}{
		{
			name:       "有效目录",
			args:       []string{writeCatalogFile(t, valid)},
			wantCode:   exitOK,
			wantStdout: "1 个插件",
		},
		{
			name:     "无效目录",
			args:     []string{writeCatalogFile(t, `{"formatVersion": 2}`)},
			wantCode: exitFailure,
		},
		{
			name:     "文件不存在",
			args:     []string{filepath.Join(t.TempDir(), "missing.json")},
			wantCode: exitFailure,
		},
		{
			name:     "缺少文件参数",
			args:     nil,
			wantCode: exitUsage,
		},
		{
			name:     "多余文件参数",
			args:     []string{"a.json", "b.json"},
			wantCode: exitUsage,
		},
		{
			name:     "帮助",
			args:     []string{"-h"},
			wantCode: exitOK,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := runCatalogCheck(context.Background(), tc.args, &stdout, &stderr)
			if got != tc.wantCode {
				t.Fatalf("runCatalogCheck() = %d, want %d; stderr: %q", got, tc.wantCode, stderr.String())
			}
			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Fatalf("stdout = %q, want substring %q", stdout.String(), tc.wantStdout)
			}
			if got == exitFailure && stderr.Len() == 0 {
				t.Fatal("失败必须向 stderr 输出原因")
			}
		})
	}
}

func TestRunDispatchesCatalogCheck(t *testing.T) {
	var stdout, stderr bytes.Buffer
	got := run(context.Background(), []string{"catalog-check", "-h"}, &stdout, &stderr)
	if got != exitOK || !strings.Contains(stdout.String(), "目录文件") {
		t.Fatalf("run(catalog-check -h) = %d, stdout: %q", got, stdout.String())
	}
}

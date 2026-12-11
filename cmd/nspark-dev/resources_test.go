package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunResourcesListsMembers 验证 resources 子命令输出将打包的成员且不写包。
func TestRunResourcesListsMembers(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "project")
	if code := run(context.Background(), []string{"create", "-id", "dev.example.resources", "-name", "资源检查", "-host-api", "1", "-nsgo", "0.5.0", dir}, &bytes.Buffer{}, &bytes.Buffer{}); code != exitOK {
		t.Fatalf("create = %d", code)
	}
	assets := filepath.Join(dir, "assets")
	if err := os.MkdirAll(assets, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assets, "notes.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"resources", "-resource", "assets", dir}, &stdout, &stderr)
	if code != exitOK {
		t.Fatalf("resources = %d, stderr = %q", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"manifest.json", "assets/notes.txt", "将打包"} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q：%s", want, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "bundle.js")); err == nil {
		t.Fatal("resources 不应写入包内文件")
	}
}

// TestRunResourcesRejectsMissingProject 验证缺少目录时给出用法错误。
func TestRunResourcesRejectsMissingProject(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"resources"}, &stdout, &stderr); code != exitUsage {
		t.Fatalf("resources(no args) = %d", code)
	}
	if !strings.Contains(stderr.String(), "需要且只能提供一个项目目录") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

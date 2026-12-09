package preview

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// TestScanProjectTracksWatchedFiles 验证只收集白名单文件并跳过依赖/构建目录。
func TestScanProjectTracksWatchedFiles(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "manifest.json", `{"format":"nspark-plugin"}`)
	writeFile(t, dir, "src/main.tsx", "export const value = 1;\n")
	writeFile(t, dir, "assets/icon.png", "png")
	writeFile(t, dir, "notes.txt", "not watched")
	writeFile(t, dir, ".git/config", "not watched")
	writeFile(t, dir, "node_modules/pkg/index.js", "not watched")

	first, err := scanProject(dir)
	if err != nil {
		t.Fatalf("scanProject() error = %v", err)
	}
	for _, want := range []string{"manifest.json", "src/main.tsx", "assets/icon.png"} {
		if _, ok := first[want]; !ok {
			t.Fatalf("snapshot missing %q: %v", want, first)
		}
	}
	for _, unwanted := range []string{"notes.txt", ".git/config", "node_modules/pkg/index.js"} {
		if _, ok := first[unwanted]; ok {
			t.Fatalf("snapshot unexpectedly contains %q", unwanted)
		}
	}

	writeFile(t, dir, "src/main.tsx", "export const value = 2;\n")
	second, err := scanProject(dir)
	if err != nil {
		t.Fatalf("second scanProject() error = %v", err)
	}
	if first["src/main.tsx"] == second["src/main.tsx"] {
		t.Fatalf("source stamp did not change: %+v", second["src/main.tsx"])
	}
}

// TestScanProjectContentDigestDetectsSameSizeEdit 验证 mtime 未变时仍能发现
// 文本内容变化。
func TestScanProjectContentDigestDetectsSameSizeEdit(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "src/main.tsx", "export const value = 1;\n")
	path := filepath.Join(dir, "src", "main.tsx")

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat(source) error = %v", err)
	}
	first, err := scanProject(dir)
	if err != nil {
		t.Fatalf("scanProject() error = %v", err)
	}

	writeFile(t, dir, "src/main.tsx", "export const value = 2;\n")
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatalf("Chtimes(source) error = %v", err)
	}
	second, err := scanProject(dir)
	if err != nil {
		t.Fatalf("second scanProject() error = %v", err)
	}
	if first["src/main.tsx"] == second["src/main.tsx"] {
		t.Fatalf("source stamp did not change with identical size and mtime: %+v", second["src/main.tsx"])
	}
}

// TestWatchReportsChange 验证文件变化后重新编译并回调新结果。
func TestWatchReportsChange(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "src/main.tsx", "export const value = 1;\n")

	changed := make(chan project.Compiled, 4)
	failures := make(chan error, 4)
	compile := func(context.Context, string, string) (project.Compiled, error) {
		return project.Compiled{Source: project.DefaultSource, Bundle: "next"}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errs := make(chan error, 1)
	go func() {
		errs <- watch(ctx, dir, project.DefaultSource, compile, func(next project.Compiled) {
			changed <- next
		}, func(err error) {
			failures <- err
		}, 10*time.Millisecond)
	}()

	// 等首轮快照完成，再制造一次保存。
	time.Sleep(200 * time.Millisecond)
	writeFile(t, dir, "src/main.tsx", "export const value = 2;\n")

	select {
	case next := <-changed:
		if next.Bundle != "next" {
			t.Fatalf("changed bundle = %q", next.Bundle)
		}
	case err := <-failures:
		t.Fatalf("watch reported error: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not report the change")
	}

	cancel()
	select {
	case err := <-errs:
		if err != nil {
			t.Fatalf("watch() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not stop after cancel")
	}
}

// TestWatchReportsCompileErrorAndRecovers 验证编译失败不终止监听，后续保存可恢复。
func TestWatchReportsCompileErrorAndRecovers(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "src/main.tsx", "export const value = 1;\n")

	changed := make(chan project.Compiled, 4)
	failures := make(chan error, 4)
	attempts := 0
	compile := func(context.Context, string, string) (project.Compiled, error) {
		attempts++
		if attempts == 1 {
			return project.Compiled{}, errors.New("syntax error")
		}
		return project.Compiled{Bundle: "recovered"}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		_ = watch(ctx, dir, project.DefaultSource, compile, func(next project.Compiled) {
			changed <- next
		}, func(err error) {
			failures <- err
		}, 10*time.Millisecond)
	}()

	time.Sleep(200 * time.Millisecond)
	writeFile(t, dir, "src/main.tsx", "export const value = 2;\n")
	select {
	case err := <-failures:
		if err == nil {
			t.Fatal("expected a compile error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not report the compile error")
	}

	writeFile(t, dir, "src/main.tsx", "export const value = 3;\n")
	select {
	case next := <-changed:
		if next.Bundle != "recovered" {
			t.Fatalf("recovered bundle = %q", next.Bundle)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not recover after a later save")
	}
}

// TestWatchStopsOnCancel 验证取消后监听 goroutine 退出。
func TestWatchStopsOnCancel(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "src/main.tsx", "export const value = 1;\n")

	ctx, cancel := context.WithCancel(context.Background())
	errs := make(chan error, 1)
	go func() {
		errs <- watch(ctx, dir, project.DefaultSource,
			func(context.Context, string, string) (project.Compiled, error) {
				return project.Compiled{Bundle: "next"}, nil
			},
			func(project.Compiled) {},
			func(error) {},
			10*time.Millisecond,
		)
	}()

	cancel()
	select {
	case err := <-errs:
		if err != nil {
			t.Fatalf("watch() error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("watch did not stop after cancel")
	}
}

// writeFile 在 dir 下创建文件及父目录。
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()

	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", path, err)
	}
}

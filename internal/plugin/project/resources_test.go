package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestFileCollectorDedupesSameFile 验证同一逻辑文件只保留一次。
func TestFileCollectorDedupesSameFile(t *testing.T) {
	collector := newFileCollector(testLimits())
	file := packFile{name: "data/help.txt"}
	if err := collector.add(file); err != nil {
		t.Fatalf("add() error = %v", err)
	}
	if err := collector.add(file); err != nil {
		t.Fatalf("second add() error = %v", err)
	}

	files, err := collector.finish()
	if err != nil {
		t.Fatalf("finish() error = %v", err)
	}
	if len(files) != 1 || files[0].name != file.name {
		t.Fatalf("files = %+v, want one %q", files, file.name)
	}
}

// TestFileCollectorRejectsCaseCollision 验证大小写不敏感冲突。
func TestFileCollectorRejectsCaseCollision(t *testing.T) {
	collector := newFileCollector(testLimits())
	if err := collector.add(packFile{name: "Assets/Icon.png", data: []byte("a")}); err != nil {
		t.Fatalf("add() error = %v", err)
	}
	if err := collector.add(packFile{name: "assets/icon.png", data: []byte("b")}); err != nil {
		t.Fatalf("add() error = %v", err)
	}

	if _, err := collector.finish(); !errors.Is(err, ErrResourceConflict) {
		t.Fatalf("finish() error = %v, want ErrResourceConflict", err)
	}
}

// TestFileCollectorRejectsAncestorCaseConflict 验证隐式祖先的大小写冲突。
//
// Windows 会为 "assets/icon.png" 隐式创建 "assets" 目录；它与文件 "Assets"
// 是同一路径的不同大小写表示，必须在写入归档前拒绝。
func TestFileCollectorRejectsAncestorCaseConflict(t *testing.T) {
	collector := newFileCollector(testLimits())
	if err := collector.add(packFile{name: "Assets", data: []byte("file")}); err != nil {
		t.Fatalf("add(Assets) error = %v", err)
	}
	if err := collector.add(packFile{name: "assets/icon.png", data: []byte("png")}); err != nil {
		t.Fatalf("add(assets/icon.png) error = %v", err)
	}

	if _, err := collector.finish(); !errors.Is(err, ErrResourceConflict) {
		t.Fatalf("finish() error = %v, want ErrResourceConflict", err)
	}
}

// TestFileCollectorRejectsPathTypeConflict 验证文件与其子路径不能同时存在。
func TestFileCollectorRejectsPathTypeConflict(t *testing.T) {
	collector := newFileCollector(testLimits())
	if err := collector.add(packFile{name: "assets", data: []byte("file")}); err != nil {
		t.Fatalf("add(assets) error = %v", err)
	}
	if err := collector.add(packFile{name: "assets/icon.png", data: []byte("png")}); err != nil {
		t.Fatalf("add(assets/icon.png) error = %v", err)
	}

	if _, err := collector.finish(); !errors.Is(err, ErrResourceConflict) {
		t.Fatalf("finish() error = %v, want ErrResourceConflict", err)
	}
}

// TestResourceWalkSharedVisitBudget 验证多个显式资源根共享同一访问预算。
//
// 两个空目录根各含一个空子目录，单独扫描各访问 2 次（低于上限 3），
// 合并扫描 4 次时必须在第二个根下降前拒绝，不能因为每次 walk 都新建
// 计数器而绕过。
func TestResourceWalkSharedVisitBudget(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"a", "b"} {
		if err := os.MkdirAll(filepath.Join(dir, name, "inner"), 0o755); err != nil {
			t.Fatalf("MkdirAll(%q) error = %v", name, err)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot() error = %v", err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("Root.Close() error = %v", err)
		}
	}()

	limits := testLimits()
	limits.Entries = 3
	collector := newFileCollector(limits)
	for _, logical := range []string{"a", "b"} {
		err := collectResource(context.Background(), root, logical, "bundle.js", collector)
		if logical == "a" {
			if err != nil {
				t.Fatalf("collectResource(a) error = %v", err)
			}

			continue
		}
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("collectResource(b) error = %v, want ErrLimitExceeded", err)
		}
	}
}

// TestResourceWalkSharedBudgetKeepsDedup 验证共享预算内重复资源仍正常去重。
func TestResourceWalkSharedBudgetKeepsDedup(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatalf("Mkdir(data) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "data", "help.txt"), []byte("help"), 0o644); err != nil {
		t.Fatalf("WriteFile(help.txt) error = %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot() error = %v", err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("Root.Close() error = %v", err)
		}
	}()

	limits := testLimits()
	limits.Entries = 8
	collector := newFileCollector(limits)
	for range 2 {
		if err := collectResource(context.Background(), root, "data", "bundle.js", collector); err != nil {
			t.Fatalf("collectResource(data) error = %v", err)
		}
	}

	files, err := collector.finish()
	if err != nil {
		t.Fatalf("finish() error = %v", err)
	}
	if len(files) != 1 || files[0].name != "data/help.txt" {
		t.Fatalf("files = %+v, want one data/help.txt", files)
	}
}

// TestResourceSingleFileRootSharesVisitBudget 验证重复单文件根也消耗共享预算。
func TestResourceSingleFileRootSharesVisitBudget(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "help.txt"), []byte("help"), 0o644); err != nil {
		t.Fatalf("WriteFile(help.txt) error = %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot() error = %v", err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("Root.Close() error = %v", err)
		}
	}()

	limits := testLimits()
	limits.Entries = 2
	collector := newFileCollector(limits)
	for i := range 3 {
		err := collectResource(context.Background(), root, "help.txt", "bundle.js", collector)
		if i < 2 {
			if err != nil {
				t.Fatalf("collectResource(%d) error = %v", i, err)
			}

			continue
		}
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("collectResource(%d) error = %v, want ErrLimitExceeded", i, err)
		}
	}
}

// TestFileCollectorLimits 验证条目、路径、深度与总字节限额。
func TestFileCollectorLimits(t *testing.T) {
	t.Run("entries", func(t *testing.T) {
		limits := testLimits()
		limits.Entries = 1
		collector := newFileCollector(limits)
		if err := collector.add(packFile{name: "a.js", data: []byte("a")}); err != nil {
			t.Fatalf("add() error = %v", err)
		}
		if err := collector.add(packFile{name: "b.js", data: []byte("b")}); !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("add() error = %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("path bytes", func(t *testing.T) {
		limits := testLimits()
		limits.PathBytes = 3
		collector := newFileCollector(limits)
		if err := collector.add(packFile{name: "long.js", data: []byte("a")}); !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("add() error = %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("depth", func(t *testing.T) {
		limits := testLimits()
		limits.Depth = 1
		collector := newFileCollector(limits)
		if err := collector.add(packFile{name: "a/b.js", data: []byte("a")}); !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("add() error = %v, want ErrLimitExceeded", err)
		}
	})

	t.Run("total bytes", func(t *testing.T) {
		limits := testLimits()
		limits.TotalBytes = 4
		collector := newFileCollector(limits)
		if err := collector.add(packFile{name: "a.js", data: []byte("12345")}); !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("add() error = %v, want ErrLimitExceeded", err)
		}
	})
}

package project

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// openCompileFS 打开测试项目的只读根并返回编译文件系统。
func openCompileFS(t *testing.T, dir string, ctx context.Context) (*compileFS, func()) {
	t.Helper()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot() error = %v", err)
	}

	return newCompileFS(ctx, root), func() {
		if err := root.Close(); err != nil {
			t.Errorf("Root.Close() error = %v", err)
		}
	}
}

// TestCompileFSRejectsOversizedFile 验证单文件 4 MiB 上限。
func TestCompileFSRejectsOversizedFile(t *testing.T) {
	dir, _ := createTestProject(t)
	big := make([]byte, maxCompileFileBytes+1)
	if err := os.WriteFile(filepath.Join(dir, "src", "big.ts"), big, 0o644); err != nil {
		t.Fatalf("WriteFile(big.ts) error = %v", err)
	}

	compile, closeRoot := openCompileFS(t, dir, context.Background())
	defer closeRoot()

	if _, err := compile.Open("src/big.ts"); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Open(big.ts) error = %v, want ErrLimitExceeded", err)
	}
}

// TestCompileFSRejectsTooManyReads 验证 4096 次文件打开上限。
func TestCompileFSRejectsTooManyReads(t *testing.T) {
	dir, _ := createTestProject(t)
	compile, closeRoot := openCompileFS(t, dir, context.Background())
	defer closeRoot()

	compile.reads = maxCompileReads
	if _, err := compile.Open("src/main.tsx"); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Open() error = %v, want ErrLimitExceeded", err)
	}
}

// TestCompileFSRejectsTotalBytes 验证累计 32 MiB 读取上限。
func TestCompileFSRejectsTotalBytes(t *testing.T) {
	dir, _ := createTestProject(t)
	compile, closeRoot := openCompileFS(t, dir, context.Background())
	defer closeRoot()

	file, err := compile.Open("src/main.tsx")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("File.Close() error = %v", err)
		}
	}()

	compile.total = maxCompileTotalBytes - 1
	if _, err := file.Read(make([]byte, 2)); !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Read() error = %v, want ErrLimitExceeded", err)
	}
}

// TestCompileFSRejectsSymlink 验证逐段拒绝链接。
func TestCompileFSRejectsSymlink(t *testing.T) {
	dir, _ := createTestProject(t)
	link := filepath.Join(dir, "src", "link.ts")
	if err := os.Symlink(filepath.Join(dir, "src", "main.tsx"), link); err != nil {
		t.Skipf("creating symlink is unavailable: %v", err)
	}

	compile, closeRoot := openCompileFS(t, dir, context.Background())
	defer closeRoot()

	if _, err := compile.Open("src/link.ts"); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("Open(link.ts) error = %v, want ErrUnsafePath", err)
	}
}

// TestCompileFSChecksCancellation 验证打开与读取阶段传播取消。
func TestCompileFSChecksCancellation(t *testing.T) {
	dir, _ := createTestProject(t)
	ctx, cancel := context.WithCancel(context.Background())
	compile, closeRoot := openCompileFS(t, dir, ctx)
	defer closeRoot()

	file, err := compile.Open("src/main.tsx")
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("File.Close() error = %v", err)
		}
	}()

	cancel()
	if _, err := file.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Read() error = %v, want context.Canceled", err)
	}
	if _, err := compile.Open("src/main.tsx"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Open() error = %v, want context.Canceled", err)
	}
}

// TestCompileFSMissingFileKeepsNotExist 验证缺失文件保留 fs.ErrNotExist。
func TestCompileFSMissingFileKeepsNotExist(t *testing.T) {
	dir, _ := createTestProject(t)
	compile, closeRoot := openCompileFS(t, dir, context.Background())
	defer closeRoot()

	if _, err := compile.Open("src/missing.ts"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Open(missing) error = %v, want fs.ErrNotExist", err)
	}
}

// TestCompileFSFinishClosesLeakedHandles 验证编译返回后释放未关闭的句柄。
func TestCompileFSFinishClosesLeakedHandles(t *testing.T) {
	dir, _ := createTestProject(t)
	compile, closeRoot := openCompileFS(t, dir, context.Background())
	defer closeRoot()

	if _, err := compile.Open("src/main.tsx"); err != nil {
		t.Fatalf("Open(main.tsx) error = %v", err)
	}
	if len(compile.open) != 1 {
		t.Fatalf("tracked handles = %d, want 1", len(compile.open))
	}
	if err := compile.finish(); err != nil {
		t.Fatalf("finish() error = %v", err)
	}
	if len(compile.open) != 0 {
		t.Fatalf("tracked handles after finish = %d, want 0", len(compile.open))
	}
}

// TestCompileFSFinishAfterCallerClosedDirectory 验证调用方关闭目录句柄后
// finish 不会把它当作未关闭句柄再次关闭并误报错误。
func TestCompileFSFinishAfterCallerClosedDirectory(t *testing.T) {
	dir, _ := createTestProject(t)
	compile, closeRoot := openCompileFS(t, dir, context.Background())
	defer closeRoot()

	handle, err := compile.Open("src")
	if err != nil {
		t.Fatalf("Open(src) error = %v", err)
	}
	if err := handle.Close(); err != nil {
		t.Fatalf("Handle.Close() error = %v", err)
	}
	if len(compile.open) != 0 {
		t.Fatalf("tracked handles after Close = %d, want 0", len(compile.open))
	}
	if err := compile.finish(); err != nil {
		t.Fatalf("finish() error = %v", err)
	}
}

// TestCompileFSFinishAggregatesCanceledRead 验证被调用方忽略的取消仍会汇总。
func TestCompileFSFinishAggregatesCanceledRead(t *testing.T) {
	dir, _ := createTestProject(t)
	ctx, cancel := context.WithCancel(context.Background())
	compile, closeRoot := openCompileFS(t, dir, ctx)
	defer closeRoot()

	file, err := compile.Open("src/main.tsx")
	if err != nil {
		t.Fatalf("Open(main.tsx) error = %v", err)
	}

	cancel()
	// 调用方按 bundler 的方式忽略错误，finish 仍必须报告取消。
	_, _ = file.Read(make([]byte, 1))
	if err := file.Close(); err != nil {
		t.Fatalf("File.Close() error = %v", err)
	}
	if err := compile.finish(); !errors.Is(err, context.Canceled) {
		t.Fatalf("finish() error = %v, want context.Canceled", err)
	}
}

// TestCompileFSFinishAggregatesDirectoryReadError 验证对目录句柄的 Read 错误
// 即使被调用方忽略，也会由 finish 汇总；这覆盖 fs.ReadFile 读取目录的情形。
func TestCompileFSFinishAggregatesDirectoryReadError(t *testing.T) {
	dir, _ := createTestProject(t)
	compile, closeRoot := openCompileFS(t, dir, context.Background())
	defer closeRoot()

	handle, err := compile.Open("src")
	if err != nil {
		t.Fatalf("Open(src) error = %v", err)
	}
	if _, readErr := io.ReadAll(handle); readErr == nil {
		t.Fatal("io.ReadAll(directory) error = nil, want a read error")
	}
	if err := handle.Close(); err != nil {
		t.Fatalf("Handle.Close() error = %v", err)
	}
	if err := compile.finish(); err == nil {
		t.Fatal("finish() error = nil, want recorded directory read error")
	}
}

// TestCompileFSDirectoryReadDirHonorsCancel 验证目录列举同样检查上下文并汇总。
func TestCompileFSDirectoryReadDirHonorsCancel(t *testing.T) {
	dir, _ := createTestProject(t)
	ctx, cancel := context.WithCancel(context.Background())
	compile, closeRoot := openCompileFS(t, dir, ctx)
	defer closeRoot()

	handle, err := compile.Open("src")
	if err != nil {
		t.Fatalf("Open(src) error = %v", err)
	}
	dirFile, ok := handle.(fs.ReadDirFile)
	if !ok {
		t.Fatalf("Open(src) type = %T, want fs.ReadDirFile", handle)
	}

	cancel()
	if _, err := dirFile.ReadDir(-1); !errors.Is(err, context.Canceled) {
		t.Fatalf("ReadDir() error = %v, want context.Canceled", err)
	}
	if err := handle.Close(); err != nil {
		t.Fatalf("Handle.Close() error = %v", err)
	}
	if err := compile.finish(); !errors.Is(err, context.Canceled) {
		t.Fatalf("finish() error = %v, want context.Canceled", err)
	}
}

// 确保 compileFile 仍然实现 io.Reader 的常规语义。
var _ io.Reader = (*compileFile)(nil)

package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// extractToTemp 打开归档并解包到新的临时目录，返回目录路径。
func extractToTemp(t *testing.T, archive *Archive) string {
	t.Helper()

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("os.OpenRoot() error = %v", err)
	}
	t.Cleanup(func() { _ = root.Close() })

	if err := archive.Extract(context.Background(), root); err != nil {
		t.Fatalf("Extract() error = %v", err)
	}

	return dir
}

// readExtracted 读取解包后的文件内容。
func readExtracted(t *testing.T, dir, name string) []byte {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("read extracted %q error = %v", name, err)
	}

	return data
}

func TestExtractFilesAndDirectories(t *testing.T) {
	t.Parallel()

	data := buildZip(t,
		zipEntrySpec{name: "manifest.json", data: []byte("{}")},
		zipEntrySpec{name: "empty.txt"},
		zipEntrySpec{name: "assets/", mode: fs.ModeDir | 0o755},
		zipEntrySpec{name: "assets/icon.png", data: []byte("PNG")},
	)
	archive := openArchive(t, data, testLimits(len(data)))
	dir := extractToTemp(t, archive)

	if got := string(readExtracted(t, dir, "manifest.json")); got != "{}" {
		t.Errorf("manifest.json = %q, want %q", got, "{}")
	}
	if got := readExtracted(t, dir, "empty.txt"); len(got) != 0 {
		t.Errorf("empty.txt = %q, want empty", got)
	}
	if got := string(readExtracted(t, dir, "assets/icon.png")); got != "PNG" {
		t.Errorf("assets/icon.png = %q, want %q", got, "PNG")
	}

	info, err := os.Stat(filepath.Join(dir, "assets"))
	if err != nil {
		t.Fatalf("stat assets error = %v", err)
	}
	if !info.IsDir() {
		t.Fatal("assets is not a directory")
	}
}

func TestExtractNestedPath(t *testing.T) {
	t.Parallel()

	data := buildZip(t,
		zipEntrySpec{name: "a/", mode: fs.ModeDir | 0o755},
		zipEntrySpec{name: "a/b/", mode: fs.ModeDir | 0o755},
		zipEntrySpec{name: "a/b/c.txt", data: []byte("nested")},
	)
	archive := openArchive(t, data, testLimits(len(data)))
	dir := extractToTemp(t, archive)

	if got := string(readExtracted(t, dir, "a/b/c.txt")); got != "nested" {
		t.Errorf("a/b/c.txt = %q, want %q", got, "nested")
	}
}

func TestExtractDoesNotOverwriteExistingFile(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "keep.txt", data: []byte("new")})
	archive := openArchive(t, data, testLimits(len(data)))

	dir := t.TempDir()
	path := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatalf("seed existing file error = %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("os.OpenRoot() error = %v", err)
	}
	defer root.Close()

	err = archive.Extract(context.Background(), root)
	if !errors.Is(err, ErrEntryExists) {
		t.Fatalf("Extract() error = %v, want ErrEntryExists", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read existing file error = %v", err)
	}
	if string(got) != "old" {
		t.Fatalf("existing file = %q, want %q", got, "old")
	}
}

func TestExtractRejectsCorruptCRC(t *testing.T) {
	t.Parallel()

	payload := []byte("CRC-CORRUPTION-PAYLOAD-1234567890")
	data := buildZip(t, zipEntrySpec{name: "payload.bin", data: payload})

	index := bytes.Index(data, payload)
	if index < 0 {
		t.Fatal("payload not found in ZIP")
	}
	data[index+len(payload)/2] ^= 0xff

	archive := openArchive(t, data, testLimits(len(data)))

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("os.OpenRoot() error = %v", err)
	}
	defer root.Close()

	err = archive.Extract(context.Background(), root)
	if !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("Extract() error = %v, want ErrCorruptArchive", err)
	}
}

func TestExtractRejectsZeroExpectedCRC(t *testing.T) {
	t.Parallel()

	// 标准库在无数据描述符且期望 CRC 为 0 时会跳过比较，本包必须仍然校验。
	payload := []byte("zero-crc-but-not-empty")
	data := buildRawZip(t, "zero.bin", payload, 0)
	archive := openArchive(t, data, testLimits(len(data)))

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("os.OpenRoot() error = %v", err)
	}
	defer root.Close()

	err = archive.Extract(context.Background(), root)
	if !errors.Is(err, ErrCorruptArchive) {
		t.Fatalf("Extract() error = %v, want ErrCorruptArchive", err)
	}
}

func TestExtractContextCanceled(t *testing.T) {
	t.Parallel()

	data := buildZip(t, zipEntrySpec{name: "a.txt", data: []byte("a")})
	archive := openArchive(t, data, testLimits(len(data)))

	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("os.OpenRoot() error = %v", err)
	}
	defer root.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := archive.Extract(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatalf("Extract() error = %v, want context.Canceled", err)
	}
}

func TestExtractNilRoot(t *testing.T) {
	t.Parallel()

	data := buildZip(t)
	archive := openArchive(t, data, testLimits(len(data)))

	if err := archive.Extract(context.Background(), nil); !errors.Is(err, ErrInvalidArchive) {
		t.Fatalf("Extract(nil) error = %v, want ErrInvalidArchive", err)
	}
}

func TestExtractDirectoryReadBudgetDoesNotLimitData(t *testing.T) {
	t.Parallel()

	payload := bytes.Repeat([]byte("0123456789"), 64*1024/10)
	data := buildZip(t, zipEntrySpec{name: "large.bin", method: zip.Store, data: payload})

	limits := testLimits(len(data))
	// 预算足以读取中央目录，但远小于文件数据；解包不应再受该预算约束。
	limits.DirectoryReadBytes = 4096

	archive := openArchive(t, data, limits)
	dir := extractToTemp(t, archive)

	if got := readExtracted(t, dir, "large.bin"); !bytes.Equal(got, payload) {
		t.Fatalf("large.bin content mismatch: got %d bytes, want %d", len(got), len(payload))
	}
}

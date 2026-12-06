package project

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// testCreateOptions 返回与默认测试宿主匹配的最小创建参数。
func testCreateOptions() CreateOptions {
	return CreateOptions{
		ID:             "dev.example.minimal",
		Name:           "示例插件",
		Version:        "0.1.0",
		HostAPIVersion: 1,
		NSGoVersion:    SupportedNSGoVersion,
	}
}

// testLimits 返回接近开发校验限额的可用于测试的小限额。
func testLimits() archive.Limits {
	return archive.Limits{
		ArchiveBytes:       1 << 20,
		DirectoryReadBytes: 1 << 20,
		Entries:            64,
		PathBytes:          512,
		Depth:              16,
		FileBytes:          1 << 20,
		TotalBytes:         4 << 20,
		CompressionRatio:   1000,
	}
}

// testPolicy 返回与默认项目清单匹配的显式策略。
func testPolicy() install.Policy {
	return install.Policy{
		Limits:        testLimits(),
		ManifestBytes: 1 << 16,
		Host: manifest.Host{
			APIVersion:  1,
			NSGoVersion: SupportedNSGoVersion,
		},
	}
}

// createTestProject 用公开 Create 创建最小项目。
func createTestProject(t *testing.T) (string, manifest.Manifest) {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "minimal")
	m, err := Create(context.Background(), dir, testCreateOptions())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	return dir, m
}

// stubCompile 返回本次测试显式注入的编译器。
//
// 编译器不再写入包级可变状态；调用方通过 packWithCompiler 传入。
func stubCompile(t *testing.T, fn compileFunc) compileFunc {
	t.Helper()

	return fn
}

// stubBundle 返回固定内容的测试编译器，并校验默认入口路径。
func stubBundle(t *testing.T, bundle string) compileFunc {
	t.Helper()

	return stubCompile(t, func(_ fs.FS, entry string) (string, error) {
		if entry != DefaultSource {
			t.Errorf("compiler entry = %q, want %q", entry, DefaultSource)
		}

		return bundle, nil
	})
}

// packWithCompiler 用本次测试显式注入的编译器调用内部打包实现。
func packWithCompiler(
	ctx context.Context,
	dir, output string,
	options PackOptions,
	compile compileFunc,
) (manifest.Manifest, error) {
	return pack(ctx, dir, output, options, compile)
}

// unusedCompiler 是拒绝被调用的测试编译器，用于预期在编译前失败的用例。
func unusedCompiler(t *testing.T) compileFunc {
	t.Helper()

	return func(fs.FS, string) (string, error) {
		t.Fatal("compiler must not run")

		return "", nil
	}
}

// writeFile 在项目内写入测试文件，并创建必要父目录。
func writeFile(t *testing.T, root, logical, data string) {
	t.Helper()

	path := filepath.Join(root, filepath.FromSlash(logical))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("MkdirAll(%q) error = %v", logical, err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", logical, err)
	}
}

// rewriteManifest 读取项目清单、执行修改并重新写入严格 JSON。
func rewriteManifest(t *testing.T, dir string, mutate func(*manifest.Manifest)) manifest.Manifest {
	t.Helper()

	path := filepath.Join(dir, manifest.Filename)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(manifest) error = %v", err)
	}
	m, err := manifest.Parse(data)
	if err != nil {
		t.Fatalf("Parse(manifest) error = %v", err)
	}
	mutate(&m)

	encoded, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("Marshal(manifest) error = %v", err)
	}
	encoded = append(encoded, '\n')
	if err := os.WriteFile(path, encoded, 0o644); err != nil {
		t.Fatalf("WriteFile(manifest) error = %v", err)
	}

	parsed, err := manifest.Parse(encoded)
	if err != nil {
		t.Fatalf("Parse(rewritten manifest) error = %v", err)
	}

	return parsed
}

// writeManifestRaw 用原始文本替换项目清单，用于构造坏清单。
func writeManifestRaw(t *testing.T, dir, data string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, manifest.Filename), []byte(data), 0o644); err != nil {
		t.Fatalf("WriteFile(manifest) error = %v", err)
	}
}

// treeEntry 是测试期间用于比较源树不变的最小快照。
type treeEntry struct {
	mode fs.FileMode
	data string
}

// snapshotTree 记录目录树中的相对路径、模式与普通文件内容。
func snapshotTree(t *testing.T, root string) map[string]treeEntry {
	t.Helper()

	snapshot := make(map[string]treeEntry)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		value := treeEntry{mode: info.Mode()}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			value.data = string(data)
		}
		snapshot[filepath.ToSlash(rel)] = value

		return nil
	})
	if err != nil {
		t.Fatalf("snapshotTree(%q) error = %v", root, err)
	}

	return snapshot
}

// assertTreeEqual 确认打包前后源树完全一致。
func assertTreeEqual(t *testing.T, before, after map[string]treeEntry) {
	t.Helper()

	if len(before) != len(after) {
		t.Fatalf("source tree entry count changed: before %d, after %d", len(before), len(after))
	}
	for name, want := range before {
		got, ok := after[name]
		if !ok {
			t.Fatalf("source tree lost %q", name)
		}
		if got != want {
			t.Fatalf("source tree entry %q changed: before %+v, after %+v", name, want, got)
		}
	}
}

// readZipMembers 读取 ZIP 全部普通成员内容。
func readZipMembers(t *testing.T, filename string) map[string]string {
	t.Helper()

	reader, err := zip.OpenReader(filename)
	if err != nil {
		t.Fatalf("zip.OpenReader(%q) error = %v", filename, err)
	}
	defer func() {
		if err := reader.Close(); err != nil {
			t.Errorf("zip.Close() error = %v", err)
		}
	}()

	members := make(map[string]string)
	for _, file := range reader.File {
		if file.FileInfo().IsDir() {
			continue
		}
		data, err := readZipFile(file)
		if err != nil {
			t.Fatalf("read ZIP member %q error = %v", file.Name, err)
		}
		members[file.Name] = string(data)
	}

	return members
}

// readZipFile 读取单个 ZIP 成员内容。
func readZipFile(file *zip.File) ([]byte, error) {
	body, err := file.Open()
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(body)

	return data, errors.Join(readErr, body.Close())
}

// sortedKeys 返回 map 的排序键。
func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	return keys
}

// assertZipNames 比较 ZIP 成员名称集合。
func assertZipNames(t *testing.T, members map[string]string, want ...string) {
	t.Helper()

	got := sortedKeys(members)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ZIP members = %v, want %v", got, want)
	}
}

// assertNoStaging 确认父目录只留下调用方可见的输出，没有暂存目录。
func assertNoStaging(t *testing.T, parent string) {
	t.Helper()

	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatalf("ReadDir(%q) error = %v", parent, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "nspark-pack-") || strings.HasPrefix(entry.Name(), "nspark-install-") {
			t.Fatalf("staging directory %q was not cleaned", entry.Name())
		}
	}
}

// verifyPackage 用正式安装准备复核生成的包。
func verifyPackage(t *testing.T, filename string) {
	t.Helper()

	prepared, err := install.Prepare(context.Background(), filename, t.TempDir(), testPolicy())
	if err != nil {
		t.Fatalf("install.Prepare() error = %v", err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("Prepared.Close() error = %v", err)
	}
}

// mustNotExist 确认路径不存在。
func mustNotExist(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Lstat(path); err == nil {
		t.Fatalf("%q unexpectedly exists", path)
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Lstat(%q) error = %v", path, err)
	}
}

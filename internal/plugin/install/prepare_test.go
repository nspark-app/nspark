package install

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// zipEntry 描述测试用 ZIP 条目。
type zipEntry struct {
	name string
	data []byte
	mode fs.FileMode
}

// manifestTemplate 是测试用最小合法清单模板。
const manifestTemplate = `{
  "format": "nspark-plugin",
  "formatVersion": 1,
  "target": %q,
  "id": "dev.example.demo",
  "name": "Demo",
  "version": "1.0.0",
  "entry": %q,
  "icon": %q,
  "hostApiVersion": %d,
  "runtime": {"nsgo": %q},
  "capabilities": ["clipboard.read"]
}`

// manifestJSON 生成指定目标、入口、图标与兼容性字段的清单。
func manifestJSON(target, entry, icon string, hostAPI uint32, nsgo string) string {
	return fmt.Sprintf(manifestTemplate, target, entry, icon, hostAPI, nsgo)
}

// validManifest 返回与默认宿主匹配的合法无签名清单。
func validManifest() string {
	return manifestJSON("nspark", "bundle.js", "assets/icon.png", 1, "0.5.0")
}

// validEntries 返回合法包内容，附带的辅助文件只用于验证保存而非执行。
func validEntries() []zipEntry {
	return []zipEntry{
		{name: "manifest.json", data: []byte(validManifest())},
		{name: "bundle.js", data: []byte("console.log('demo');")},
		{name: "assets/icon.png", data: []byte("PNG")},
		{name: "tools/helper.dat", data: []byte("auxiliary-not-executed")},
	}
}

// buildZip 用标准库写入器生成内存 ZIP。
func buildZip(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()

	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		if entry.mode != 0 {
			header.SetMode(entry.mode)
		}

		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatalf("CreateHeader(%q) error = %v", entry.name, err)
		}
		if len(entry.data) > 0 {
			if _, err := file.Write(entry.data); err != nil {
				t.Fatalf("write %q error = %v", entry.name, err)
			}
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close ZIP writer error = %v", err)
	}

	return buf.Bytes()
}

// writePackage 把 ZIP 内容写入指定目录下的文件。
func writePackage(t *testing.T, dir, name string, entries ...zipEntry) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, buildZip(t, entries...), 0o644); err != nil {
		t.Fatalf("write package %q error = %v", name, err)
	}

	return path
}

// writeRaw 写入非 ZIP 内容，用于损坏包测试。
func writeRaw(t *testing.T, dir, name string, data []byte) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write raw package %q error = %v", name, err)
	}

	return path
}

// testPolicy 返回正常包可用的显式策略。
func testPolicy() Policy {
	return Policy{
		Limits: archive.Limits{
			ArchiveBytes:       1 << 20,
			DirectoryReadBytes: 1 << 20,
			Entries:            64,
			PathBytes:          512,
			Depth:              16,
			FileBytes:          1 << 20,
			TotalBytes:         1 << 20,
			CompressionRatio:   1000,
		},
		ManifestBytes: 1 << 16,
		Host: manifest.Host{
			APIVersion:   1,
			NSGoVersion:  "0.5.0",
			Capabilities: []string{"clipboard.read"},
		},
	}
}

// assertStage 确认错误带指定阶段分类。
func assertStage(t *testing.T, err error, want Stage) {
	t.Helper()

	var stageErr *Error
	if !errors.As(err, &stageErr) {
		t.Fatalf("error %v is not *install.Error", err)
	}
	if stageErr.Stage != want {
		t.Fatalf("error stage = %q, want %q (err = %v)", stageErr.Stage, want, err)
	}
}

// assertOnlyEntries 确认目录中只有期望的名称。
func assertOnlyEntries(t *testing.T, dir string, allowed ...string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q) error = %v", dir, err)
	}

	want := make(map[string]struct{}, len(allowed))
	for _, name := range allowed {
		want[name] = struct{}{}
	}
	for _, entry := range entries {
		if _, ok := want[entry.Name()]; !ok {
			t.Fatalf("unexpected leftover %q in %q", entry.Name(), dir)
		}
	}
	if len(entries) != len(allowed) {
		t.Fatalf("directory %q has %d entries, want %d", dir, len(entries), len(allowed))
	}
}

func TestPrepareValidUnsignedPackage(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	stagingParent := t.TempDir()
	filename := writePackage(t, sourceDir, "demo.nspp", validEntries()...)

	prepared, err := Prepare(context.Background(), filename, stagingParent, testPolicy())
	if err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	defer func() {
		if err := prepared.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	}()

	dir := prepared.Directory()
	if dir == "" {
		t.Fatal("Directory() = empty")
	}
	if filepath.Dir(dir) != stagingParent {
		t.Fatalf("staging directory %q is not directly under %q", dir, stagingParent)
	}
	if !strings.HasPrefix(filepath.Base(dir), stagingPattern) {
		t.Fatalf("staging directory base %q lacks prefix %q", filepath.Base(dir), stagingPattern)
	}

	for name, want := range map[string]string{
		"manifest.json":    validManifest(),
		"bundle.js":        "console.log('demo');",
		"assets/icon.png":  "PNG",
		"tools/helper.dat": "auxiliary-not-executed",
	} {
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil {
			t.Fatalf("read staged %q error = %v", name, err)
		}
		if string(got) != want {
			t.Fatalf("staged %q = %q, want %q", name, got, want)
		}
	}

	m := prepared.Manifest()
	if m.ID != "dev.example.demo" || m.Version != "1.0.0" || m.Entry != "bundle.js" {
		t.Fatalf("unexpected manifest preview: %+v", m)
	}
	if m.Icon != "assets/icon.png" || len(m.Capabilities) != 1 {
		t.Fatalf("unexpected manifest resources/capabilities: %+v", m)
	}

	// 辅助文件只保存不执行；Prepare 不产生任何执行标记。
	if _, err := os.Stat(filepath.Join(stagingParent, "executed.marker")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unexpected execution marker: %v", err)
	}
}

func TestPrepareValidatesDeclaredProcessResources(t *testing.T) {
	for _, test := range []struct {
		name    string
		entries []zipEntry
		wantErr bool
	}{
		{
			name: "valid executable and directory",
			entries: []zipEntry{
				{name: "tools/helper.exe", data: []byte("not executed")},
				{name: "data/", mode: fs.ModeDir | 0o755},
			},
		},
		{
			name:    "missing executable",
			entries: []zipEntry{{name: "data/", mode: fs.ModeDir | 0o755}},
			wantErr: true,
		},
		{
			name:    "missing working directory",
			entries: []zipEntry{{name: "tools/helper.exe", data: []byte("not executed")}},
			wantErr: true,
		},
		{
			name: "executable is a directory",
			entries: []zipEntry{
				{name: "tools/helper.exe/", mode: fs.ModeDir | 0o755},
				{name: "data/", mode: fs.ModeDir | 0o755},
			},
			wantErr: true,
		},
		{
			name: "working directory is a file",
			entries: []zipEntry{
				{name: "tools/helper.exe", data: []byte("not executed")},
				{name: "data", data: []byte("not a directory")},
			},
			wantErr: true,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			manifestData := strings.Replace(validManifest(), `"capabilities": ["clipboard.read"]`,
				`"capabilities": ["clipboard.read"], "processes": [{"id":"helper","path":"tools/helper.exe","workingDirectory":"data"}]`, 1)
			entries := []zipEntry{
				{name: "manifest.json", data: []byte(manifestData)},
				{name: "bundle.js", data: []byte("throw new Error('never run')")},
				{name: "assets/icon.png", data: []byte("PNG")},
			}
			entries = append(entries, test.entries...)
			filename := writePackage(t, t.TempDir(), "process.nspp", entries...)
			prepared, err := Prepare(t.Context(), filename, t.TempDir(), testPolicy())
			if test.wantErr {
				if !errors.Is(err, ErrInvalidProcess) {
					t.Fatalf("Prepare() error = %v, want ErrInvalidProcess", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Prepare() error = %v", err)
			}
			if err := prepared.Close(); err != nil {
				t.Errorf("Prepared.Close() error = %v", err)
			}
		})
	}
}

func TestPrepareAcceptsUppercaseExtension(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	stagingParent := t.TempDir()
	filename := writePackage(t, sourceDir, "demo.NSPP", validEntries()...)

	prepared, err := Prepare(context.Background(), filename, stagingParent, testPolicy())
	if err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestPrepareRejectsInput(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()

	plainZip := []zipEntry{
		{name: "package.json", data: []byte(`{"name":"foreign"}`)},
		{name: "bundle.js", data: []byte("console.log('foreign');")},
	}
	if err := os.Mkdir(filepath.Join(sourceDir, "dir.nspp"), 0o755); err != nil {
		t.Fatalf("create directory package error = %v", err)
	}

	tests := []struct {
		name      string
		filename  string
		wantIs    error
		wantStage Stage
	}{
		{
			name:      "zip extension",
			filename:  writePackage(t, sourceDir, "demo.zip", validEntries()...),
			wantIs:    ErrInvalidExtension,
			wantStage: StageInput,
		},
		{
			name:      "original nsgopkg extension",
			filename:  writePackage(t, sourceDir, "demo.nsgopkg", plainZip...),
			wantIs:    ErrInvalidExtension,
			wantStage: StageInput,
		},
		{
			name:      "renamed nsgopkg content",
			filename:  writePackage(t, sourceDir, "renamed.nspp", plainZip...),
			wantIs:    ErrMissingManifest,
			wantStage: StageArchive,
		},
		{
			name:      "missing file",
			filename:  filepath.Join(sourceDir, "missing.nspp"),
			wantIs:    fs.ErrNotExist,
			wantStage: StageInput,
		},
		{
			name:      "directory",
			filename:  filepath.Join(sourceDir, "dir.nspp"),
			wantIs:    ErrNotRegularFile,
			wantStage: StageInput,
		},
		{
			name:      "corrupt archive",
			filename:  writeRaw(t, sourceDir, "corrupt.nspp", []byte("this is not a zip archive")),
			wantIs:    archive.ErrCorruptArchive,
			wantStage: StageArchive,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stagingParent := t.TempDir()

			_, err := Prepare(context.Background(), tt.filename, stagingParent, testPolicy())
			if !errors.Is(err, tt.wantIs) {
				t.Fatalf("Prepare() error = %v, want %v", err, tt.wantIs)
			}
			assertStage(t, err, tt.wantStage)
			assertOnlyEntries(t, stagingParent)
		})
	}
}

func TestPrepareRequiresExactRootManifest(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		entries []zipEntry
	}{
		{
			name: "nested manifest",
			entries: []zipEntry{
				{name: "sub/manifest.json", data: []byte(validManifest())},
				{name: "bundle.js", data: []byte("console.log('demo');")},
				{name: "assets/icon.png", data: []byte("PNG")},
			},
		},
		{
			name: "non canonical manifest name",
			entries: []zipEntry{
				{name: "Manifest.json", data: []byte(validManifest())},
				{name: "bundle.js", data: []byte("console.log('demo');")},
				{name: "assets/icon.png", data: []byte("PNG")},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sourceDir := t.TempDir()
			stagingParent := t.TempDir()
			filename := writePackage(t, sourceDir, "demo.nspp", tt.entries...)

			_, err := Prepare(context.Background(), filename, stagingParent, testPolicy())
			if !errors.Is(err, ErrMissingManifest) {
				t.Fatalf("Prepare() error = %v, want ErrMissingManifest", err)
			}
			assertStage(t, err, StageArchive)
			assertOnlyEntries(t, stagingParent)
		})
	}
}

func TestPrepareRejectsInvalidManifest(t *testing.T) {
	t.Parallel()

	base := validManifest()
	tests := []struct {
		name      string
		manifest  string
		wantIs    error
		wantStage Stage
	}{
		{
			name:      "wrong target",
			manifest:  manifestJSON("other", "bundle.js", "assets/icon.png", 1, "0.5.0"),
			wantIs:    manifest.ErrUnsupportedTarget,
			wantStage: StageManifest,
		},
		{
			name:      "malformed json",
			manifest:  `{"format":`,
			wantIs:    manifest.ErrInvalidManifest,
			wantStage: StageManifest,
		},
		{
			name:      "unsupported format version",
			manifest:  strings.Replace(base, `"formatVersion": 1`, `"formatVersion": 2`, 1),
			wantIs:    manifest.ErrUnsupportedFormatVersion,
			wantStage: StageManifest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sourceDir := t.TempDir()
			stagingParent := t.TempDir()
			entries := []zipEntry{
				{name: "manifest.json", data: []byte(tt.manifest)},
				{name: "bundle.js", data: []byte("console.log('demo');")},
				{name: "assets/icon.png", data: []byte("PNG")},
			}
			filename := writePackage(t, sourceDir, "demo.nspp", entries...)

			_, err := Prepare(context.Background(), filename, stagingParent, testPolicy())
			if !errors.Is(err, tt.wantIs) {
				t.Fatalf("Prepare() error = %v, want %v", err, tt.wantIs)
			}
			assertStage(t, err, tt.wantStage)
			assertOnlyEntries(t, stagingParent)
		})
	}
}

func TestPrepareRejectsManifestOverLimit(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	stagingParent := t.TempDir()
	filename := writePackage(t, sourceDir, "demo.nspp", validEntries()...)

	policy := testPolicy()
	policy.ManifestBytes = int64(len(validManifest())) - 1

	_, err := Prepare(context.Background(), filename, stagingParent, policy)
	if !errors.Is(err, ErrManifestTooLarge) {
		t.Fatalf("Prepare() error = %v, want ErrManifestTooLarge", err)
	}
	assertStage(t, err, StageArchive)
	assertOnlyEntries(t, stagingParent)
}

func TestPrepareRequiresExactEntryAndIconNames(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		entry  string
		icon   string
		wantIs error
	}{
		{name: "entry case differs", entry: "Bundle.js", icon: "assets/icon.png", wantIs: ErrMissingEntry},
		{name: "icon case differs", entry: "bundle.js", icon: "assets/Icon.png", wantIs: ErrMissingIcon},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sourceDir := t.TempDir()
			stagingParent := t.TempDir()
			entries := []zipEntry{
				{name: "manifest.json", data: []byte(manifestJSON("nspark", tt.entry, tt.icon, 1, "0.5.0"))},
				{name: "bundle.js", data: []byte("console.log('demo');")},
				{name: "assets/icon.png", data: []byte("PNG")},
			}
			filename := writePackage(t, sourceDir, "demo.nspp", entries...)

			_, err := Prepare(context.Background(), filename, stagingParent, testPolicy())
			if !errors.Is(err, tt.wantIs) {
				t.Fatalf("Prepare() error = %v, want %v", err, tt.wantIs)
			}
			assertStage(t, err, StageValidation)
			assertOnlyEntries(t, stagingParent)
		})
	}
}

func TestPrepareRejectsInvalidResources(t *testing.T) {
	t.Parallel()

	manifestEntry := zipEntry{name: "manifest.json", data: []byte(validManifest())}
	tests := []struct {
		name    string
		entries []zipEntry
		wantIs  error
	}{
		{
			name: "missing entry",
			entries: []zipEntry{
				manifestEntry,
				{name: "assets/icon.png", data: []byte("PNG")},
			},
			wantIs: ErrMissingEntry,
		},
		{
			name: "empty entry",
			entries: []zipEntry{
				manifestEntry,
				{name: "bundle.js"},
				{name: "assets/icon.png", data: []byte("PNG")},
			},
			wantIs: ErrInvalidEntry,
		},
		{
			name: "entry is directory",
			entries: []zipEntry{
				manifestEntry,
				{name: "bundle.js/", mode: fs.ModeDir | 0o755},
				{name: "assets/icon.png", data: []byte("PNG")},
			},
			wantIs: ErrInvalidEntry,
		},
		{
			name: "missing icon",
			entries: []zipEntry{
				manifestEntry,
				{name: "bundle.js", data: []byte("console.log('demo');")},
			},
			wantIs: ErrMissingIcon,
		},
		{
			name: "icon is directory",
			entries: []zipEntry{
				manifestEntry,
				{name: "bundle.js", data: []byte("console.log('demo');")},
				{name: "assets/icon.png/", mode: fs.ModeDir | 0o755},
			},
			wantIs: ErrMissingIcon,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			sourceDir := t.TempDir()
			stagingParent := t.TempDir()
			sentinel := filepath.Join(stagingParent, "sentinel.txt")
			if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
				t.Fatalf("write sentinel error = %v", err)
			}
			filename := writePackage(t, sourceDir, "demo.nspp", tt.entries...)

			_, err := Prepare(context.Background(), filename, stagingParent, testPolicy())
			if !errors.Is(err, tt.wantIs) {
				t.Fatalf("Prepare() error = %v, want %v", err, tt.wantIs)
			}
			assertStage(t, err, StageValidation)
			assertOnlyEntries(t, stagingParent, "sentinel.txt")
		})
	}
}

func TestPrepareCompatibility(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	filename := writePackage(t, sourceDir, "demo.nspp", validEntries()...)

	tests := []struct {
		name    string
		host    manifest.Host
		wantIs  error
		wantAPI uint32
	}{
		{
			name:    "host api mismatch",
			host:    manifest.Host{APIVersion: 2, NSGoVersion: "0.5.0", Capabilities: []string{"clipboard.read"}},
			wantIs:  manifest.ErrIncompatibleHostAPI,
			wantAPI: 2,
		},
		{
			name:    "host api not configured",
			host:    manifest.Host{NSGoVersion: "0.5.0", Capabilities: []string{"clipboard.read"}},
			wantIs:  manifest.ErrIncompatibleHostAPI,
			wantAPI: 0,
		},
		{
			name:    "old nsgo does not match current fixture",
			host:    manifest.Host{APIVersion: 1, NSGoVersion: "0.4.0", Capabilities: []string{"clipboard.read"}},
			wantIs:  manifest.ErrIncompatibleNSGo,
			wantAPI: 1,
		},
		{
			name:    "capability missing",
			host:    manifest.Host{APIVersion: 1, NSGoVersion: "0.5.0"},
			wantIs:  manifest.ErrUnsupportedCapability,
			wantAPI: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			stagingParent := t.TempDir()
			policy := testPolicy()
			policy.Host = tt.host

			_, err := Prepare(context.Background(), filename, stagingParent, policy)
			if !errors.Is(err, tt.wantIs) {
				t.Fatalf("Prepare() error = %v, want %v", err, tt.wantIs)
			}
			assertStage(t, err, StageCompatibility)
			assertOnlyEntries(t, stagingParent)
		})
	}
}

func TestPrepareRejectsInvalidPolicyAndStagingParent(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	filename := writePackage(t, sourceDir, "demo.nspp", validEntries()...)
	parentFile := filepath.Join(sourceDir, "not-a-directory")
	if err := os.WriteFile(parentFile, []byte("x"), 0o644); err != nil {
		t.Fatalf("write parent file error = %v", err)
	}

	tests := []struct {
		name      string
		parent    string
		mutate    func(*Policy)
		wantIs    error
		wantStage Stage
	}{
		{
			name:      "zero manifest bytes",
			parent:    t.TempDir(),
			mutate:    func(p *Policy) { p.ManifestBytes = 0 },
			wantIs:    ErrInvalidPolicy,
			wantStage: StageInput,
		},
		{
			name:      "relative staging parent",
			parent:    "relative-staging",
			wantIs:    ErrInvalidStagingParent,
			wantStage: StageInput,
		},
		{
			name:      "staging parent is file",
			parent:    parentFile,
			wantIs:    ErrInvalidStagingParent,
			wantStage: StageInput,
		},
		{
			name:      "staging parent missing",
			parent:    filepath.Join(sourceDir, "missing-parent"),
			wantIs:    ErrInvalidStagingParent,
			wantStage: StageInput,
		},
		{
			name:      "invalid archive limits",
			parent:    t.TempDir(),
			mutate:    func(p *Policy) { p.Limits.FileBytes = 0 },
			wantIs:    archive.ErrInvalidLimits,
			wantStage: StageArchive,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			policy := testPolicy()
			if tt.mutate != nil {
				tt.mutate(&policy)
			}

			_, err := Prepare(context.Background(), filename, tt.parent, policy)
			if !errors.Is(err, tt.wantIs) {
				t.Fatalf("Prepare() error = %v, want %v", err, tt.wantIs)
			}
			assertStage(t, err, tt.wantStage)
		})
	}
}

func TestPrepareContextCanceled(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	stagingParent := t.TempDir()
	filename := writePackage(t, sourceDir, "demo.nspp", validEntries()...)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := Prepare(ctx, filename, stagingParent, testPolicy())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare() error = %v, want context.Canceled", err)
	}
	assertStage(t, err, StageInput)
	assertOnlyEntries(t, stagingParent)
}

// stagingDirCancelContext 在观察到暂存子目录出现后报告取消。
//
// 仅用于确定性地模拟暂存建立后的取消；Prepare 与 archive 均只通过 Err
// 观察取消，因此无需额外关闭 Done 通道。
type stagingDirCancelContext struct {
	context.Context
	parent string
}

// Err 在暂存父目录出现本次准备子目录后返回 context.Canceled。
func (c stagingDirCancelContext) Err() error {
	entries, err := os.ReadDir(c.parent)
	if err == nil {
		for _, entry := range entries {
			if entry.IsDir() && strings.HasPrefix(entry.Name(), stagingPattern) {
				return context.Canceled
			}
		}
	}

	return c.Context.Err()
}

func TestPrepareCancelsAfterStaging(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	stagingParent := t.TempDir()
	filename := writePackage(t, sourceDir, "demo.nspp", validEntries()...)

	sentinel := filepath.Join(stagingParent, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write sentinel error = %v", err)
	}

	ctx := stagingDirCancelContext{Context: context.Background(), parent: stagingParent}
	_, err := Prepare(ctx, filename, stagingParent, testPolicy())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Prepare() error = %v, want context.Canceled", err)
	}
	assertStage(t, err, StageExtract)
	assertOnlyEntries(t, stagingParent, "sentinel.txt")
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
		t.Fatalf("sentinel content = %q, %v", got, err)
	}
}

func TestPreparedIndependentStagingAndClose(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	stagingParent := t.TempDir()
	filename := writePackage(t, sourceDir, "demo.nspp", validEntries()...)

	sentinel := filepath.Join(stagingParent, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write sentinel error = %v", err)
	}

	first, err := Prepare(context.Background(), filename, stagingParent, testPolicy())
	if err != nil {
		t.Fatalf("first Prepare() error = %v", err)
	}
	second, err := Prepare(context.Background(), filename, stagingParent, testPolicy())
	if err != nil {
		t.Fatalf("second Prepare() error = %v", err)
	}

	firstDir, secondDir := first.Directory(), second.Directory()
	if firstDir == secondDir {
		t.Fatalf("two preparations share staging directory %q", firstDir)
	}

	// 预览返回深复制，调用方修改切片不能污染 Prepared。
	preview := second.Manifest()
	preview.Capabilities[0] = "mutated"
	if got := second.Manifest().Capabilities[0]; got != "clipboard.read" {
		t.Fatalf("Manifest() slice not cloned: %q", got)
	}

	if err := first.Close(); err != nil {
		t.Fatalf("first Close() error = %v", err)
	}
	if _, err := os.Stat(firstDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("first staging directory still exists: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(secondDir, "bundle.js")); err != nil || string(got) != "console.log('demo');" {
		t.Fatalf("second staging content = %q, %v", got, err)
	}
	if first.Directory() != "" {
		t.Fatalf("closed Directory() = %q, want empty", first.Directory())
	}
	if err := first.Close(); err != nil {
		t.Fatalf("idempotent first Close() error = %v", err)
	}

	if err := second.Close(); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}
	if _, err := os.Stat(secondDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("second staging directory still exists: %v", err)
	}

	// 关闭暂存不等于删除调用方父目录中的既有内容。
	assertOnlyEntries(t, stagingParent, "sentinel.txt")
	if got, err := os.ReadFile(sentinel); err != nil || string(got) != "keep" {
		t.Fatalf("sentinel content = %q, %v", got, err)
	}
}

func TestNilPreparedClose(t *testing.T) {
	t.Parallel()

	var prepared *Prepared

	if err := prepared.Close(); err != nil {
		t.Fatalf("nil Close() error = %v", err)
	}
	if prepared.Directory() != "" {
		t.Fatalf("nil Directory() = %q, want empty", prepared.Directory())
	}
	if prepared.Manifest().ID != "" {
		t.Fatalf("nil Manifest() = %+v, want zero value", prepared.Manifest())
	}
}

func TestPreparePreservesExistingVersionsAndData(t *testing.T) {
	t.Parallel()

	sourceDir := t.TempDir()
	stagingParent := t.TempDir()

	sentinels := map[string]string{
		"current.json": `{"version":"0.9.0"}`,
		filepath.Join("versions", "0.9.0", "bundle.js"):               "old-bundle",
		filepath.Join("plugin-data", "dev.example.demo", "data.json"): `{"keep":true}`,
	}
	for name, content := range sentinels {
		path := filepath.Join(stagingParent, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create sentinel parent %q error = %v", name, err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatalf("write sentinel %q error = %v", name, err)
		}
	}

	valid := writePackage(t, sourceDir, "valid.nspp", validEntries()...)
	prepared, err := Prepare(context.Background(), valid, stagingParent, testPolicy())
	if err != nil {
		t.Fatalf("Prepare() error = %v", err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// 准备失败同样不能触碰旧版本、数据和当前指针。
	broken := writePackage(t, sourceDir, "broken.nspp",
		zipEntry{name: "manifest.json", data: []byte(validManifest())},
		zipEntry{name: "assets/icon.png", data: []byte("PNG")},
	)
	if _, err := Prepare(context.Background(), broken, stagingParent, testPolicy()); !errors.Is(err, ErrMissingEntry) {
		t.Fatalf("Prepare(broken) error = %v, want ErrMissingEntry", err)
	}

	for name, want := range sentinels {
		got, err := os.ReadFile(filepath.Join(stagingParent, name))
		if err != nil {
			t.Fatalf("read sentinel %q error = %v", name, err)
		}
		if string(got) != want {
			t.Fatalf("sentinel %q = %q, want %q", name, got, want)
		}
	}
	assertOnlyEntries(t, stagingParent, "current.json", "versions", "plugin-data")
}

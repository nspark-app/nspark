package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
)

// TestCreateWritesMinimalProject 验证生成目录包含最小合法项目与空能力清单。
func TestCreateWritesMinimalProject(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "minimal")

	m, err := Create(context.Background(), dir, testCreateOptions())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if m.Format != manifest.Format || m.Target != manifest.Target {
		t.Fatalf("manifest identity = %q/%q", m.Format, m.Target)
	}
	if m.ID != testCreateOptions().ID || m.Name != testCreateOptions().Name || m.Version != testCreateOptions().Version {
		t.Fatalf("manifest metadata = %+v", m)
	}
	if m.Entry != defaultEntry {
		t.Fatalf("Entry = %q, want %q", m.Entry, defaultEntry)
	}
	if m.Category != "" {
		t.Fatalf("Category = %q, want empty", m.Category)
	}
	if m.Icon != "" {
		t.Fatalf("Icon = %q, want empty", m.Icon)
	}
	if len(m.Capabilities) != 0 {
		t.Fatalf("Capabilities = %v, want empty", m.Capabilities)
	}
	if m.Runtime.NSGo != SupportedNSGoVersion {
		t.Fatalf("Runtime.NSGo = %q, want %q", m.Runtime.NSGo, SupportedNSGoVersion)
	}

	// 磁盘上的清单必须再次通过严格解析。
	data, err := os.ReadFile(filepath.Join(dir, manifest.Filename))
	if err != nil {
		t.Fatalf("ReadFile(manifest) error = %v", err)
	}
	parsed, err := manifest.Parse(data)
	if err != nil {
		t.Fatalf("Parse(manifest) error = %v", err)
	}
	if parsed.ID != m.ID || parsed.Entry != m.Entry {
		t.Fatalf("parsed manifest = %+v, want %+v", parsed, m)
	}

	tsx, err := os.ReadFile(filepath.Join(dir, "src", "main.tsx"))
	if err != nil {
		t.Fatalf("ReadFile(src/main.tsx) error = %v", err)
	}
	if !strings.Contains(string(tsx), "mount(App)") {
		t.Fatalf("src/main.tsx missing mount call:\n%s", tsx)
	}
	if !strings.Contains(string(tsx), `const pluginName = "示例插件";`) {
		t.Fatalf("src/main.tsx missing plugin name:\n%s", tsx)
	}

	readme, err := os.ReadFile(filepath.Join(dir, "README.md"))
	if err != nil {
		t.Fatalf("ReadFile(README.md) error = %v", err)
	}
	for _, want := range []string{
		"nspark-dev pack", "当前边界", SupportedNSGoVersion, "category", "32 个 Unicode 字符",
		"plugin.resource", "nspark/resource", "16 MiB", "filesystem.read", "filesystem.write", "32 MiB", "逐路径 ACL",
		"titleSearch.configure", "process.launch", "辅助程序", "nspark/title-search",
		"nspark-dev preview", "提供受限 Host", "host.available() 只表示当前作用域绑定了 Host",
		`host.call("process.query"`, "stdout, exitCode", "nspark/process", "首次调用时分别确认",
		"plugin.storage.getItem", "plugin.storage.setItem", "同一插件的多个实例共享", "nspark-dev run",
		"NSGo 自带的 Storage 在插件运行时禁用", "按 UTF-8 字节序排序",
		"```nspark-plugin\n", "releaseAsset", "CI 发布", "-release-tag", "v0.1.0",
	} {
		if !strings.Contains(string(readme), want) {
			t.Fatalf("README.md missing %q:\n%s", want, readme)
		}
	}

	gitignore, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil {
		t.Fatalf("ReadFile(.gitignore) error = %v", err)
	}
	for _, want := range []string{"*.nspp", "dist/", ".nspark-cache/", ".nsgo/"} {
		if !strings.Contains(string(gitignore), want) {
			t.Fatalf(".gitignore missing %q:\n%s", want, gitignore)
		}
	}

	tsconfig, err := os.ReadFile(filepath.Join(dir, "tsconfig.json"))
	if err != nil {
		t.Fatalf("ReadFile(tsconfig.json) error = %v", err)
	}
	if !strings.Contains(string(tsconfig), "./.nsgo/tsconfig.json") {
		t.Fatalf("tsconfig.json missing NSGo extends:\n%s", tsconfig)
	}

	workflow, err := os.ReadFile(filepath.Join(dir, ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatalf("ReadFile(.github/workflows/release.yml) error = %v", err)
	}
	for _, want := range []string{
		"pull_request:", "branches:", "tags:\n      - \"v*\"", "nspark-dev pack", "nspark-dev check",
		"permissions:\n  contents: read", "persist-credentials: false",
		"if ($env:GITHUB_REF_TYPE -ceq 'tag')", "$tagArgs = @('-release-tag', $env:GITHUB_REF_NAME)",
		"@tagArgs dist/plugin.nspp",
		"runs-on: windows-latest", "New-Item -ItemType Directory -Path dist -Force",
		"nspark-dev test-install -host-api 1 -nsgo 0.5.0 dist/plugin.nspp",
		"action-gh-release", "dist/plugin.nspp",
	} {
		if !strings.Contains(string(workflow), want) {
			t.Fatalf("release.yml missing %q:\n%s", want, workflow)
		}
	}
	verify, publish, found := strings.Cut(string(workflow), "\n  release:\n")
	if !found || strings.Contains(verify, "contents: write") || strings.Contains(verify, "action-gh-release") ||
		strings.Contains(publish, "checkout@") || strings.Contains(publish, "nspark-dev ") {
		t.Fatalf("verification and publication must be isolated:\n%s", workflow)
	}
	const tagPush = "if: github.event_name == 'push' && github.ref_type == 'tag'"
	if !strings.Contains(verify, "actions/upload-artifact@") || !strings.Contains(verify, tagPush) ||
		!strings.Contains(publish, "needs: verify\n    "+tagPush) || !strings.Contains(publish, "contents: write") ||
		!strings.Contains(publish, "actions/download-artifact@") || !strings.Contains(publish, "action-gh-release") {
		t.Fatalf("missing verified tag artifact handoff:\n%s", workflow)
	}

	// 只生成约定文件，不额外创建图标或构建产物。
	var names []string
	err = filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		names = append(names, filepath.ToSlash(rel))

		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir() error = %v", err)
	}
	sort.Strings(names)
	want := []string{".", ".github", ".github/workflows", ".github/workflows/release.yml", ".gitignore", "README.md", "manifest.json", "src", "src/main.tsx", "tsconfig.json"}
	if strings.Join(names, "\n") != strings.Join(want, "\n") {
		t.Fatalf("project files = %v, want %v", names, want)
	}
}

func TestCreateResourceExampleIncludesReadOnlyResourceWorkflow(t *testing.T) {
	options := testCreateOptions()
	options.Example = "resource"
	directory := filepath.Join(t.TempDir(), "resource")
	plugin, err := Create(t.Context(), directory, options)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plugin.Capabilities, []string{capability.Resource}) {
		t.Fatalf("resource example capabilities = %v", plugin.Capabilities)
	}
	resource, err := os.ReadFile(filepath.Join(directory, "assets", "example.txt"))
	if err != nil || string(resource) != "NSpark 包内资源示例。\n" {
		t.Fatalf("resource fixture = %q, %v", resource, err)
	}
	source, err := os.ReadFile(filepath.Join(directory, "src", "main.tsx"))
	if err != nil || !strings.Contains(string(source), `host.call<ResourceReadResponse>("plugin.resource.read"`) {
		t.Fatalf("resource example source = %q, %v", source, err)
	}
	readme, err := os.ReadFile(filepath.Join(directory, "README.md"))
	if err != nil || !strings.Contains(string(readme), "pack -capability plugin.resource -resource assets/example.txt") ||
		!strings.Contains(string(readme), "nspark/resource") {
		t.Fatalf("resource example README missing pack or DTO guidance: %v", err)
	}
	workflow, err := os.ReadFile(filepath.Join(directory, ".github", "workflows", "release.yml"))
	if err != nil || !strings.Contains(string(workflow), "pack -capability plugin.resource -resource assets/example.txt") {
		t.Fatalf("resource example workflow missing explicit capability/resource: %v", err)
	}
}

func TestCreateDiscoveryMetadata(t *testing.T) {
	t.Parallel()
	options := testCreateOptions()
	options.Name = "时钟 ```nspark-plugin \"示例\""
	options.Category = "工具 ```"
	directory := filepath.Join(t.TempDir(), "clock")
	plugin, err := Create(t.Context(), directory, options)
	if err != nil {
		t.Fatal(err)
	}
	readme, err := os.ReadFile(filepath.Join(directory, "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	const marker = "```nspark-plugin"
	if strings.Count(string(readme), marker) != 1 {
		t.Fatal("expected exactly one discovery metadata block")
	}
	_, data, _ := strings.Cut(string(readme), marker)
	data, _, closed := strings.Cut(data, "```")
	var metadata market.ThirdPartyManifest
	if err := json.Unmarshal([]byte(data), &metadata); err != nil || !closed {
		t.Fatalf("invalid discovery metadata: %v", err)
	}
	if metadata.Format != "nspark-plugin" || metadata.FormatVersion != 1 || metadata.ID != plugin.ID ||
		metadata.Name != options.Name || metadata.Category != options.Category || metadata.ReleaseAsset != "plugin.nspp" ||
		len(metadata.Permissions) != 0 || len(metadata.Platforms) != 1 || metadata.Platforms[0] != "windows" {
		t.Fatalf("metadata does not match generated project: %+v", metadata)
	}
}

// TestCreateCategory 验证分类按原值写入清单，空值不补默认分类。
func TestCreateCategory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		category string
	}{
		{name: "empty"},
		{name: "published category", category: "效率工具"},
		{name: "custom category", category: "我的专属分类"},
		{name: "32 unicode characters", category: strings.Repeat("𠮷", 32)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := filepath.Join(t.TempDir(), "minimal")
			options := testCreateOptions()
			options.Category = tt.category
			created, err := Create(t.Context(), dir, options)
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			data, err := os.ReadFile(filepath.Join(dir, manifest.Filename))
			if err != nil {
				t.Fatalf("ReadFile(manifest) error = %v", err)
			}
			parsed, err := manifest.Parse(data)
			if err != nil {
				t.Fatalf("Parse(manifest) error = %v", err)
			}
			if created.Category != tt.category || parsed.Category != tt.category {
				t.Fatalf("created/parsed categories = %q/%q, want %q",
					created.Category, parsed.Category, tt.category)
			}
			if tt.category == "" && strings.Contains(string(data), `"category"`) {
				t.Fatalf("empty category should be omitted: %s", data)
			}
		})
	}
}

// TestCreateNameLiteralRoundTrips 验证生成的 pluginName 字面量是 JSON/JS
// 兼容字符串，控制字符、引号、反斜杠、非 BMP 与标签实体文本都保持原值。
func TestCreateNameLiteralRoundTrips(t *testing.T) {
	names := []string{
		`plain`,
		`quote"name`,
		`back\slash`,
		"control\x07name",
		"tab\tnewline\nname",
		"非BMP:\U0001D173",
		`<tag attr="x">&entity;</tag>`,
		"A\x07B",
		"A\U0001D173B",
	}

	for i, name := range names {
		t.Run(fmt.Sprintf("case-%d", i), func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "minimal")
			options := testCreateOptions()
			options.Name = name
			if _, err := Create(context.Background(), dir, options); err != nil {
				t.Fatalf("Create(name=%q) error = %v", name, err)
			}

			tsx, err := os.ReadFile(filepath.Join(dir, "src", "main.tsx"))
			if err != nil {
				t.Fatalf("ReadFile(main.tsx) error = %v", err)
			}
			literal := extractPluginNameLiteral(t, tsx)
			var got string
			if err := json.Unmarshal([]byte(literal), &got); err != nil {
				t.Fatalf("Unmarshal(pluginName literal %q) error = %v", literal, err)
			}
			if got != name {
				t.Fatalf("pluginName roundtrip = %q, want %q", got, name)
			}
		})
	}
}

// extractPluginNameLiteral 提取生成 TSX 中 pluginName 的 JSON 字符串字面量。
func extractPluginNameLiteral(t *testing.T, source []byte) string {
	t.Helper()

	const prefix = "const pluginName = "
	text := string(source)
	start := strings.Index(text, prefix)
	if start < 0 {
		t.Fatalf("source is missing %q:\n%s", prefix, text)
	}
	start += len(prefix)
	end := strings.Index(text[start:], ";\n")
	if end < 0 {
		t.Fatalf("source pluginName literal is unterminated:\n%s", text)
	}

	return text[start : start+end]
}

// TestCreateRefusesExistingTarget 验证目标已存在时零修改。
func TestCreateRefusesExistingTarget(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, dir string)
	}{
		{
			name:  "empty directory",
			setup: func(t *testing.T, dir string) { t.Helper() },
		},
		{
			name: "existing file",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				writeFile(t, dir, "keep.txt", "keep")
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			target := filepath.Join(t.TempDir(), "minimal")
			if err := os.Mkdir(target, 0o755); err != nil {
				t.Fatalf("Mkdir() error = %v", err)
			}
			test.setup(t, target)
			before := snapshotTree(t, target)

			_, err := Create(context.Background(), target, testCreateOptions())
			if !errors.Is(err, ErrTargetExists) {
				t.Fatalf("Create() error = %v, want ErrTargetExists", err)
			}
			assertTreeEqual(t, before, snapshotTree(t, target))
		})
	}
}

// TestCreateInvalidOptions 验证参数错误不创建目录。
func TestCreateInvalidOptions(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*CreateOptions)
		want   error
	}{
		{name: "invalid id", mutate: func(o *CreateOptions) { o.ID = "Invalid" }, want: manifest.ErrInvalidID},
		{name: "empty name", mutate: func(o *CreateOptions) { o.Name = "" }, want: ErrInvalidOptions},
		{name: "category exceeds 32 unicode characters", mutate: func(o *CreateOptions) {
			o.Category = strings.Repeat("𠮷", 33)
		}, want: manifest.ErrInvalidManifest},
		{name: "short version", mutate: func(o *CreateOptions) { o.Version = "1.0" }, want: manifest.ErrInvalidVersion},
		{name: "zero host api", mutate: func(o *CreateOptions) { o.HostAPIVersion = 0 }, want: ErrInvalidOptions},
		{name: "old nsgo", mutate: func(o *CreateOptions) { o.NSGoVersion = "0.4.0" }, want: ErrUnsupportedNSGo},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			options := testCreateOptions()
			test.mutate(&options)
			target := filepath.Join(t.TempDir(), "minimal")

			_, err := Create(context.Background(), target, options)
			if !errors.Is(err, test.want) {
				t.Fatalf("Create() error = %v, want %v", err, test.want)
			}
			mustNotExist(t, target)
		})
	}
}

// TestCreatePreCanceled 验证预取消不创建目标目录。
func TestCreatePreCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	target := filepath.Join(t.TempDir(), "minimal")

	_, err := Create(ctx, target, testCreateOptions())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Create() error = %v, want context.Canceled", err)
	}
	mustNotExist(t, target)
}

// TestCreateMissingParent 验证父目录必须已存在。
func TestCreateMissingParent(t *testing.T) {
	target := filepath.Join(t.TempDir(), "missing", "minimal")

	_, err := Create(context.Background(), target, testCreateOptions())
	if !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("Create() error = %v, want ErrInvalidTarget", err)
	}
	mustNotExist(t, target)
}

// TestCreateRejectsLinkedParent 验证父路径中的链接组件被拒绝。
func TestCreateRejectsLinkedParent(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "nested"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("creating symlink is unavailable: %v", err)
	}

	target := filepath.Join(link, "nested", "minimal")
	_, err := Create(context.Background(), target, testCreateOptions())
	if !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("Create() error = %v, want ErrInvalidTarget", err)
	}
	mustNotExist(t, filepath.Join(real, "nested", "minimal"))
}

// TestWriteExclusiveFileRefusesExisting 验证独占写入不覆盖已有文件。
func TestWriteExclusiveFileRefusesExisting(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot() error = %v", err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Errorf("Root.Close() error = %v", err)
		}
	}()

	if err := writeExclusiveFile(root, "keep.txt", []byte("one")); err != nil {
		t.Fatalf("writeExclusiveFile(first) error = %v", err)
	}
	if err := writeExclusiveFile(root, "keep.txt", []byte("two")); err == nil {
		t.Fatal("writeExclusiveFile(second) error = nil, want existence error")
	}
	data, err := os.ReadFile(filepath.Join(dir, "keep.txt"))
	if err != nil {
		t.Fatalf("ReadFile(keep.txt) error = %v", err)
	}
	if string(data) != "one" {
		t.Fatalf("existing file changed to %q", data)
	}
}

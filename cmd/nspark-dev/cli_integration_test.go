//go:build integration

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// runCLI 在同进程内驱动真实命令分发，返回退出码与捕获的 stdout/stderr。
//
// 测试只构造临时目录和读取生成物，不执行插件、bundle 或 GUI。
func runCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), args, &stdout, &stderr)

	return code, stdout.String(), stderr.String()
}

func TestCLIExampleProjects(t *testing.T) {
	for _, test := range []struct{ name, permission, operation, resource string }{
		{"minimal", "", "mount(App)", ""},
		{"storage", "plugin.storage", "plugin.storage.setItem", ""},
		{"resource", "plugin.resource", "plugin.resource.read", "assets/example.txt"},
		{"file-read", "filesystem.read", "filesystem.read", ""},
		{"file-write", "filesystem.write", "filesystem.write", ""},
		{"background", "backgroundRunning", "clearInterval(", ""},
		{"network", "network", "fetch(", ""},
		{"open-url", "system.openURL", "openUrl(", ""},
		{"window", "window.create/manage", "window.create", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := t.TempDir()
			directory := filepath.Join(base, test.name)
			output := filepath.Join(base, "plugin.nspp")
			invoke := func(args ...string) {
				t.Helper()
				if code, _, stderr := runCLI(t, args...); code != exitOK {
					t.Fatalf("%v failed (%d): %s", args, code, stderr)
				}
			}
			invoke("create", "-id", "dev.example.cli", "-name", `测试 "示例"`, "-host-api", "1",
				"-nsgo", "0.5.0", "-example", test.name, directory)
			var permissions, flags []string
			if test.permission != "" {
				permissions = []string{test.permission}
				flags = []string{"-capability", test.permission}
			}
			compiled, err := project.CompileDevelopment(t.Context(), directory, project.DefaultSource)
			if err != nil || !slices.Equal(compiled.Manifest.Capabilities, permissions) {
				t.Fatalf("development build capabilities=%v, err=%v", compiled.Manifest.Capabilities, err)
			}
			source := readCLIFile(t, filepath.Join(directory, project.DefaultSource))
			if !strings.Contains(source, test.operation) || strings.Contains(source, "%!") {
				t.Fatalf("unexpected example source: %s", source)
			}
			readme := readCLIFile(t, filepath.Join(directory, "README.md"))
			_, block, _ := strings.Cut(readme, "```nspark-plugin\n")
			block, _, _ = strings.Cut(block, "\n```")
			var metadata market.ThirdPartyManifest
			if err := json.Unmarshal([]byte(block), &metadata); err != nil || !slices.Equal(metadata.Permissions, permissions) {
				t.Fatalf("discovery permissions=%v, err=%v", metadata.Permissions, err)
			}
			workflow := readCLIFile(t, filepath.Join(directory, ".github", "workflows", "release.yml"))
			for _, command := range []string{"pack", "check", "test-install"} {
				args := []string{command}
				if command != "pack" {
					args = append(args, "-host-api", "1", "-nsgo", "0.5.0")
				}
				args = append(args, flags...)
				if command == "pack" && test.resource != "" {
					args = append(args, "-resource", test.resource)
				}
				prefix := "nspark-dev " + strings.Join(args, " ") + " "
				if !strings.Contains(readme, prefix) || !strings.Contains(workflow, prefix) {
					t.Fatalf("missing generated command %q", prefix)
				}
				if command == "pack" {
					invoke(append(args, "-output", output, directory)...)
				} else if command == "check" {
					invoke(append(args, output)...)
					invoke(append(args, "-release-tag", "v"+compiled.Manifest.Version, output)...)
					code, stdout, stderr := runCLI(t, append(args, "-release-tag", "v9.9.9", output)...)
					if code != exitFailure || stdout != "" || !strings.Contains(stderr, "v"+compiled.Manifest.Version) {
						t.Fatalf("mismatched tag: code=%d, stdout=%q, stderr=%q", code, stdout, stderr)
					}
				} else if runtime.GOOS == "windows" {
					invoke(append(args, output)...)
				}
			}
		})
	}
}

// readCLIFile 读取文件并返回文本。
func readCLIFile(t *testing.T, filename string) string {
	t.Helper()

	data, err := os.ReadFile(filename)
	if err != nil {
		t.Fatalf("ReadFile(%q) error = %v", filename, err)
	}

	return string(data)
}

// cliZipMembers 读取 ZIP 全部普通成员内容。
func cliZipMembers(t *testing.T, filename string) map[string]string {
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
		body, err := file.Open()
		if err != nil {
			t.Fatalf("open ZIP member %q error = %v", file.Name, err)
		}
		data, readErr := io.ReadAll(body)
		closeErr := body.Close()
		if readErr != nil || closeErr != nil {
			t.Fatalf("read ZIP member %q error = %v", file.Name, errors.Join(readErr, closeErr))
		}
		members[file.Name] = string(data)
	}

	return members
}

// assertNoPackStaging 确认输出父目录只留下调用方可见的输出。
func assertNoPackStaging(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%q) error = %v", dir, err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "nspark-pack-") || strings.HasPrefix(entry.Name(), "nspark-install-") {
			t.Fatalf("暂存目录 %q 未清理", entry.Name())
		}
	}
}

// TestCLIChainCreatePackCheckTestInstall 用真实文件系统与编译链路驱动
// create → pack → check → test-install。
//
// 断言生成清单、编译入口、源树不变与正式校验通过；TSX 编译成功不等于
// 原生 UI 运行成功，本测试不启动任何窗口或插件。
func TestCLIChainCreatePackCheckTestInstall(t *testing.T) {
	base := t.TempDir()
	projectDir := filepath.Join(base, "minimal")
	outputDir := filepath.Join(base, "out")
	if err := os.Mkdir(outputDir, 0o755); err != nil {
		t.Fatalf("Mkdir(%q) error = %v", outputDir, err)
	}
	output := filepath.Join(outputDir, "minimal.nspp")

	code, stdout, stderr := runCLI(t, "create",
		"-id", "dev.example.cli", "-name", "CLI 示例", "-host-api", "1", "-nsgo", "0.5.0", projectDir)
	if code != exitOK {
		t.Fatalf("create = %d, want %d; stdout=%q stderr=%q", code, exitOK, stdout, stderr)
	}
	if !strings.Contains(stdout, "已创建插件项目") || stderr != "" {
		t.Fatalf("create output = %q / %q", stdout, stderr)
	}

	manifestData, err := os.ReadFile(filepath.Join(projectDir, manifest.Filename))
	if err != nil {
		t.Fatalf("ReadFile(manifest) error = %v", err)
	}
	created, err := manifest.Parse(manifestData)
	if err != nil {
		t.Fatalf("Parse(manifest) error = %v", err)
	}
	if created.ID != "dev.example.cli" || created.Runtime.NSGo != project.SupportedNSGoVersion {
		t.Fatalf("created manifest = %+v", created)
	}
	if len(created.Capabilities) != 0 {
		t.Fatalf("created capabilities = %v, want empty", created.Capabilities)
	}

	sourceBefore := readCLIFile(t, filepath.Join(projectDir, "src", "main.tsx"))

	code, stdout, stderr = runCLI(t, "pack",
		"-output", output, projectDir)
	if code != exitOK {
		t.Fatalf("pack = %d, want %d; stdout=%q stderr=%q", code, exitOK, stdout, stderr)
	}
	if !strings.Contains(stdout, "已打包插件包") || stderr != "" {
		t.Fatalf("pack output = %q / %q", stdout, stderr)
	}
	if _, err := os.Stat(output); err != nil {
		t.Fatalf("output package missing: %v", err)
	}
	assertNoPackStaging(t, outputDir)

	// 打包不得把生成 bundle 写回源目录，也不得改动源文件。
	if _, err := os.Lstat(filepath.Join(projectDir, filepath.FromSlash(created.Entry))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pack wrote %q into source tree: %v", created.Entry, err)
	}
	if got := readCLIFile(t, filepath.Join(projectDir, "src", "main.tsx")); got != sourceBefore {
		t.Fatal("pack modified src/main.tsx")
	}

	members := cliZipMembers(t, output)
	bundle, ok := members[created.Entry]
	if !ok {
		t.Fatalf("package missing entry %q; members = %v", created.Entry, members)
	}
	if !strings.Contains(bundle, `__require("nsgo")`) {
		t.Fatalf("compiled bundle missing nsgo runtime import")
	}
	if _, ok := members[manifest.Filename]; !ok {
		t.Fatalf("package missing %s", manifest.Filename)
	}

	// 只读取包并做结构与兼容性检查，不执行其中任何内容。
	code, stdout, stderr = runCLI(t, "check", "-host-api", "1", "-nsgo", "0.5.0", output)
	if code != exitOK || !strings.Contains(stdout, "校验通过") {
		t.Fatalf("check = %d; stdout=%q stderr=%q", code, stdout, stderr)
	}
	code, stdout, stderr = runCLI(t, "test-install", "-host-api", "1", "-nsgo", "0.5.0", output)
	if code != exitOK || !strings.Contains(stdout, "安装演练通过") || !strings.Contains(stdout, "首装已启用但未执行") {
		t.Fatalf("test-install = %d; stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// TestCLICategoryInstallRoundTrip 验证创建、真实打包、check 与安装重开均保留分类。
// 仅写入测试独占的临时目录，不运行插件，也不修改正式安装根。
func TestCLICategoryInstallRoundTrip(t *testing.T) {
	const category = "我的专属分类"
	projectDir := filepath.Join(t.TempDir(), "minimal")
	code, stdout, stderr := runCLI(
		t, "create",
		"-id", "dev.example.category", "-name", "分类示例", "-category", category,
		"-host-api", "1", "-nsgo", "0.5.0", projectDir,
	)
	if code != exitOK {
		t.Fatalf("create = %d; stdout=%q stderr=%q", code, stdout, stderr)
	}
	output := filepath.Join(t.TempDir(), "category.nspp")
	code, stdout, stderr = runCLI(t, "pack", "-output", output, projectDir)
	if code != exitOK {
		t.Fatalf("pack = %d; stdout=%q stderr=%q", code, stdout, stderr)
	}
	packed, err := manifest.Parse([]byte(cliZipMembers(t, output)[manifest.Filename]))
	if err != nil || packed.Category != category {
		t.Fatalf("packed category = %q, error = %v, want %q", packed.Category, err, category)
	}
	code, stdout, stderr = runCLI(t, "check", "-host-api", "1", "-nsgo", "0.5.0", output)
	if code != exitOK {
		t.Fatalf("check = %d; stdout=%q stderr=%q", code, stdout, stderr)
	}

	root := t.TempDir()
	store, err := install.OpenStore(t.Context(), root)
	if errors.Is(err, install.ErrUnsupportedPlatform) {
		t.Skip("当前平台不支持安装 Store，创建/打包/check 已通过")
	}
	if err != nil {
		t.Fatalf("OpenStore() error = %v", err)
	}
	t.Cleanup(func() {
		if store != nil {
			if err := store.Close(); err != nil {
				t.Errorf("Store.Close() error = %v", err)
			}
		}
	})
	prepared, err := store.Prepare(t.Context(), output, newDevPolicy(1, "0.5.0", nil))
	if prepared != nil {
		t.Cleanup(func() {
			if err := prepared.Close(); err != nil {
				t.Errorf("Prepared.Close() error = %v", err)
			}
		})
	}
	if err != nil {
		t.Fatalf("Store.Prepare() error = %v", err)
	}
	if got := prepared.Manifest().Category; got != category {
		t.Fatalf("prepared category = %q, want %q", got, category)
	}
	result, err := store.Commit(t.Context(), prepared, "")
	if err != nil || !result.Committed || result.Record.Manifest.Category != category {
		t.Fatalf("Store.Commit() = %+v, error = %v", result, err)
	}
	// 提交后的 Prepared 已转移所有权，关闭它不得删除安装版本。
	if err := prepared.Close(); err != nil {
		t.Fatalf("Prepared.Close() error = %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Store.Close() error = %v", err)
	}
	store = nil
	store, err = install.OpenStore(t.Context(), root)
	if err != nil {
		t.Fatalf("OpenStore(reopen) error = %v", err)
	}
	record, ok := store.Lookup(packed.ID)
	if !ok || record.Manifest.Category != category {
		t.Fatalf("reopened record = %+v, found = %v, want category %q", record, ok, category)
	}
}

// TestCLITestInstallUpdateReopensEnabledRecords 验证真实 CLI 的更新演练会重开 Store、
// 保留旧版本/启用标志并清理临时安装根，但不运行任一包。
func TestCLITestInstallUpdateReopensEnabledRecords(t *testing.T) {
	probe, err := install.OpenStore(t.Context(), t.TempDir())
	if errors.Is(err, install.ErrUnsupportedPlatform) {
		t.Skip("安装演练所用 Store 仅在 Windows 实现")
	}
	if err != nil {
		t.Fatalf("OpenStore(platform probe) error = %v", err)
	}
	if err := probe.Close(); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	packages := make([]string, 2)
	for index, version := range []string{"1.0.0", "2.0.0"} {
		projectDir := filepath.Join(base, "source-"+version)
		args := []string{
			"create", "-id", "dev.example.rehearsal", "-name", "安装演练示例",
			"-version", version, "-host-api", "1", "-nsgo", "0.5.0", projectDir,
		}
		if code, stdout, stderr := runCLI(t, args...); code != exitOK {
			t.Fatalf("create %s = %d; stdout=%q stderr=%q", version, code, stdout, stderr)
		}
		packages[index] = filepath.Join(base, "package-"+version+".nspp")
		if code, stdout, stderr := runCLI(t, "pack", "-output", packages[index], projectDir); code != exitOK {
			t.Fatalf("pack %s = %d; stdout=%q stderr=%q", version, code, stdout, stderr)
		}
	}

	code, stdout, stderr := runCLI(t, "test-install", "-host-api", "1", "-nsgo", "0.5.0",
		"-update", packages[1], packages[0])
	if code != exitOK || !strings.Contains(stdout, "安装与更新演练通过") || !strings.Contains(stdout, "临时文件已清理") {
		t.Fatalf("test-install update = %d; stdout=%q stderr=%q", code, stdout, stderr)
	}
}

// TestCLICreateInvalidParametersHaveNoSideEffects 验证真实参数校验在创建前拒绝。
func TestCLICreateInvalidParametersHaveNoSideEffects(t *testing.T) {
	tests := []struct {
		name  string
		extra []string
	}{
		{name: "旧 nsgo 版本", extra: []string{"-nsgo", "0.4.0"}},
		{name: "非法插件版本", extra: []string{"-version", "1.0"}},
		{name: "非法插件 ID", extra: []string{"-id", "Invalid"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "minimal")
			args := []string{"create",
				"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0"}
			args = append(args, tt.extra...)
			args = append(args, dir)

			code, stdout, stderr := runCLI(t, args...)
			if code != exitUsage {
				t.Fatalf("create = %d, want %d; stdout=%q stderr=%q", code, exitUsage, stdout, stderr)
			}
			if stdout != "" {
				t.Fatalf("stdout = %q, want empty", stdout)
			}
			if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("无效参数创建了目录 %q: %v", dir, err)
			}
		})
	}
}

// TestCLIPackBrokenTSXLeavesNoOutput 验证真实编译器拒绝语法错误且不发布输出。
func TestCLIPackBrokenTSXLeavesNoOutput(t *testing.T) {
	base := t.TempDir()
	projectDir := filepath.Join(base, "minimal")
	outputDir := filepath.Join(base, "out")
	if err := os.Mkdir(outputDir, 0o755); err != nil {
		t.Fatalf("Mkdir(%q) error = %v", outputDir, err)
	}

	code, _, stderr := runCLI(t, "create",
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", projectDir)
	if code != exitOK {
		t.Fatalf("create = %d; stderr=%q", code, stderr)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "src", "main.tsx"), []byte("function broken( {\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(main.tsx) error = %v", err)
	}

	output := filepath.Join(outputDir, "broken.nspp")
	code, stdout, stderr := runCLI(t, "pack",
		"-output", output, projectDir)
	if code != exitFailure {
		t.Fatalf("pack = %d, want %d; stdout=%q stderr=%q", code, exitFailure, stdout, stderr)
	}
	if stdout != "" {
		t.Fatalf("stdout = %q, want empty", stdout)
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("编译失败仍生成了输出 %q: %v", output, err)
	}
	assertNoPackStaging(t, outputDir)
}

// TestCLIPackWriterFailureKeepsOutput 验证真实打包后 stdout 写入失败仍返回 1，
// 并如实说明包文件可能已经生成。
func TestCLIPackWriterFailureKeepsOutput(t *testing.T) {
	base := t.TempDir()
	projectDir := filepath.Join(base, "minimal")
	outputDir := filepath.Join(base, "out")
	if err := os.Mkdir(outputDir, 0o755); err != nil {
		t.Fatalf("Mkdir(%q) error = %v", outputDir, err)
	}

	code, _, stderr := runCLI(t, "create",
		"-id", "dev.example.cli", "-name", "示例", "-host-api", "1", "-nsgo", "0.5.0", projectDir)
	if code != exitOK {
		t.Fatalf("create = %d; stderr=%q", code, stderr)
	}

	output := filepath.Join(outputDir, "minimal.nspp")
	var writeStderr bytes.Buffer
	code = runPackWith(context.Background(), []string{
		"-output", output, projectDir,
	}, project.Pack, failingWriter{}, &writeStderr)
	if code != exitFailure {
		t.Fatalf("pack = %d, want %d", code, exitFailure)
	}
	if _, err := os.Stat(output); err != nil {
		t.Fatalf("包已生成但输出失败时未保留: %v", err)
	}
	if !strings.Contains(writeStderr.String(), "可能已经生成") {
		t.Fatalf("stderr = %q, want side-effect notice", writeStderr.String())
	}
}

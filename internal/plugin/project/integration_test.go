//go:build integration

package project

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCreatePackRealCompiler 用真实 NSGo v0.5.0 编译器驱动 create → pack。
//
// 该测试需要显式 `-tags integration`，不属于默认快速测试；它不执行插件、
// 不启动 GUI，只使用临时目录中的最小项目。
func TestCreatePackRealCompiler(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "minimal")
	options := testCreateOptions()
	options.Category = "效率工具"
	m, err := Create(context.Background(), dir, options)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	before := snapshotTree(t, dir)

	outParent := t.TempDir()
	output := filepath.Join(outParent, "minimal.nspp")
	packed, err := Pack(context.Background(), dir, output, PackOptions{Policy: testPolicy()})
	if err != nil {
		t.Fatalf("Pack() error = %v", err)
	}
	if packed.ID != m.ID || packed.Entry != m.Entry || packed.Category != "效率工具" {
		t.Fatalf("Pack() manifest = %+v, want %+v", packed, m)
	}
	assertTreeEqual(t, before, snapshotTree(t, dir))

	members := readZipMembers(t, output)
	bundle := members[packed.Entry]
	if !strings.Contains(bundle, `__require("nsgo")`) {
		t.Fatalf("compiled bundle missing nsgo runtime import:\n%s", bundle)
	}
	if !strings.Contains(bundle, "示例插件") {
		t.Fatalf("compiled bundle missing template text")
	}
	verifyPackage(t, output)
	assertNoStaging(t, outParent)

	// 同一输入的真实编译产物应保持字节稳定。
	second := filepath.Join(outParent, "second.nspp")
	if _, err := Pack(context.Background(), dir, second, PackOptions{Policy: testPolicy()}); err != nil {
		t.Fatalf("second Pack() error = %v", err)
	}
	firstData, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("ReadFile(first) error = %v", err)
	}
	secondData, err := os.ReadFile(second)
	if err != nil {
		t.Fatalf("ReadFile(second) error = %v", err)
	}
	if string(firstData) != string(secondData) {
		t.Fatalf("real compiler produced non-deterministic package bytes")
	}

	// 语法错误必须被真实编译器拒绝，且不留下输出。
	source := filepath.Join(dir, "src", "main.tsx")
	if err := os.WriteFile(source, []byte("function broken( {\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(main.tsx) error = %v", err)
	}
	badOutput := filepath.Join(outParent, "bad.nspp")
	if _, err := Pack(context.Background(), dir, badOutput, PackOptions{Policy: testPolicy()}); !errors.Is(err, ErrCompile) {
		t.Fatalf("Pack(bad TSX) error = %v, want ErrCompile", err)
	}
	mustNotExist(t, badOutput)
	assertNoStaging(t, outParent)
}

// TestPackRealCompilerMissingImport 验证真实 bundler 的缺失模块/目录探测
// 保持普通编译错误，不会被 compileFS 误报为安全、限额或取消错误。
func TestPackRealCompilerMissingImport(t *testing.T) {
	tests := []struct {
		name   string
		source string
		setup  func(t *testing.T, dir string)
	}{
		{
			name:   "missing module",
			source: "import \"./missing\";\nexport const value = 1;\n",
		},
		{
			name:   "directory without index",
			source: "import \"./components\";\nexport const value = 1;\n",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(dir, "src", "components"), 0o755); err != nil {
					t.Fatalf("MkdirAll(components) error = %v", err)
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "minimal")
			if _, err := Create(context.Background(), dir, testCreateOptions()); err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if test.setup != nil {
				test.setup(t, dir)
			}
			if err := os.WriteFile(filepath.Join(dir, "src", "main.tsx"), []byte(test.source), 0o644); err != nil {
				t.Fatalf("WriteFile(main.tsx) error = %v", err)
			}

			output := filepath.Join(t.TempDir(), "missing.nspp")
			_, err := Pack(context.Background(), dir, output, PackOptions{Policy: testPolicy()})
			if !errors.Is(err, ErrCompile) {
				t.Fatalf("Pack() error = %v, want ErrCompile", err)
			}
			for _, sentinel := range []error{ErrLimitExceeded, ErrUnsafePath, context.Canceled} {
				if errors.Is(err, sentinel) {
					t.Fatalf("Pack() error = %v, must not wrap %v", err, sentinel)
				}
			}
			mustNotExist(t, output)
		})
	}
}

// TestPackRealCompilerSurfacesOversizedConfig 验证真实 bundler 会忽略的可选
// nsgo.yaml 超限读取错误，仍会被 compileFS 汇总为打包失败。
func TestPackRealCompilerSurfacesOversizedConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "minimal")
	if _, err := Create(context.Background(), dir, testCreateOptions()); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	oversized := make([]byte, maxCompileFileBytes+1)
	if err := os.WriteFile(filepath.Join(dir, "src", "nsgo.yaml"), oversized, 0o644); err != nil {
		t.Fatalf("WriteFile(nsgo.yaml) error = %v", err)
	}

	outParent := t.TempDir()
	output := filepath.Join(outParent, "config.nspp")
	_, err := Pack(context.Background(), dir, output, PackOptions{Policy: testPolicy()})
	if !errors.Is(err, ErrCompile) || !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Pack() error = %v, want ErrCompile/ErrLimitExceeded", err)
	}
	mustNotExist(t, output)
	assertNoStaging(t, outParent)
}

// TestPackRealCompilerRejectsDirectoryConfig 验证真实 bundler 会忽略的可选
// nsgo.yaml 目录读取错误，仍会被 compileFS 汇总并使打包失败。
func TestPackRealCompilerRejectsDirectoryConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "minimal")
	if _, err := Create(context.Background(), dir, testCreateOptions()); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "src", "nsgo.yaml"), 0o755); err != nil {
		t.Fatalf("MkdirAll(nsgo.yaml) error = %v", err)
	}

	outParent := t.TempDir()
	output := filepath.Join(outParent, "directory-config.nspp")
	_, err := Pack(context.Background(), dir, output, PackOptions{Policy: testPolicy()})
	if !errors.Is(err, ErrCompile) {
		t.Fatalf("Pack() error = %v, want ErrCompile", err)
	}
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Pack() error = %v, must not report a missing optional config", err)
	}
	mustNotExist(t, output)
	assertNoStaging(t, outParent)
}

// TestCreatePackRealCompilerPreservesPluginName 验证真实 create → pack 后
// 控制字符与非 BMP 字符不会退化成旧的 "AaB" / "AU0001d173" 结果。
func TestCreatePackRealCompilerPreservesPluginName(t *testing.T) {
	name := "A\x07B <tag>&\"q\" \\ 非BMP:\U0001D173"
	dir := filepath.Join(t.TempDir(), "minimal")
	options := testCreateOptions()
	options.Name = name
	if _, err := Create(context.Background(), dir, options); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	output := filepath.Join(t.TempDir(), "name.nspp")
	packed, err := Pack(context.Background(), dir, output, PackOptions{Policy: testPolicy()})
	if err != nil {
		t.Fatalf("Pack() error = %v", err)
	}
	bundle := readZipMembers(t, output)[packed.Entry]
	for _, wrong := range []string{"AaB", "AU0001d173"} {
		if strings.Contains(bundle, wrong) {
			t.Fatalf("compiled bundle contains corrupted name fragment %q", wrong)
		}
	}
	verifyPackage(t, output)
}

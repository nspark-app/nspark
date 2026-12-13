package project

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// unexpectedCompile 返回拒绝被调用的桩，用于预期在编译前失败的用例。
func unexpectedCompile(t *testing.T) compileFunc {
	t.Helper()

	return func(fs.FS, string) (string, error) {
		t.Fatal("无效输入不应调用编译器")

		return "", nil
	}
}

// TestCompileHotValidProject 验证热编译返回清单、规范入口且不写源目录。
func TestCompileHotValidProject(t *testing.T) {
	dir, _ := createTestProject(t)
	before := snapshotTree(t, dir)
	bundle := "__nsgo_hot\nconsole.log('compiled');\n"

	compile := stubCompile(t, func(fsys fs.FS, entry string) (string, error) {
		if entry != DefaultSource {
			t.Errorf("compiler entry = %q, want %q", entry, DefaultSource)
		}
		data, err := fs.ReadFile(fsys, entry)
		if err != nil {
			t.Fatalf("ReadFile(%q) error = %v", entry, err)
		}
		if !strings.Contains(string(data), "mount(App)") {
			t.Fatalf("compiled source missing template content:\n%s", data)
		}

		return bundle, nil
	})

	compiled, err := compileHotWith(context.Background(), dir, "", compile)
	if err != nil {
		t.Fatalf("compileHotWith() error = %v", err)
	}
	if compiled.Manifest.ID != testCreateOptions().ID {
		t.Fatalf("compiled manifest ID = %q", compiled.Manifest.ID)
	}
	if compiled.Source != DefaultSource {
		t.Fatalf("compiled source = %q, want %q", compiled.Source, DefaultSource)
	}
	if compiled.Bundle != bundle {
		t.Fatalf("compiled bundle = %q, want %q", compiled.Bundle, bundle)
	}
	assertTreeEqual(t, before, snapshotTree(t, dir))
}

// TestCompileHotRealBundler 验证真实 bundler 路径产出可识别为热更新的 bundle。
func TestCompileHotRealBundler(t *testing.T) {
	dir, _ := createTestProject(t)

	compiled, err := CompileHot(context.Background(), dir, "")
	if err != nil {
		t.Fatalf("CompileHot() error = %v", err)
	}
	if !strings.Contains(compiled.Bundle, "__nsgo_hot") {
		t.Fatalf("bundle does not look like a hot bundle")
	}
}

func TestCompileDevelopmentSupportsHostCapabilities(test *testing.T) {
	directory, _ := createTestProject(test)
	setManifestCapabilities(test, directory, []string{"network", "filesystem.read"})
	compiled, err := CompileDevelopment(test.Context(), directory, "")
	if err != nil || len(compiled.Manifest.Capabilities) != 2 || !strings.Contains(compiled.Bundle, "__nsgo_hot") {
		test.Fatalf("开发项目无法热编译，错误 %v", err)
	}
}

// TestCompileHotRejectsIncompatibleManifest 验证版本与能力在编译前被拒绝。
func TestCompileHotRejectsIncompatibleManifest(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(*testing.T, string)
		wantErr error
	}{
		{
			name: "旧 NSGo",
			mutate: func(t *testing.T, dir string) {
				replaceManifest(t, dir, `"nsgo": "0.5.0"`, `"nsgo": "0.4.0"`)
			},
			wantErr: ErrUnsupportedNSGo,
		},
		{
			name: "声明能力",
			mutate: func(t *testing.T, dir string) {
				setManifestCapabilities(t, dir, []string{"clipboard.read"})
			},
			wantErr: manifest.ErrUnsupportedCapability,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, _ := createTestProject(t)
			tt.mutate(t, dir)

			if _, err := compileHotWith(context.Background(), dir, "", unexpectedCompile(t)); !errors.Is(err, tt.wantErr) {
				t.Fatalf("compileHotWith() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// TestCompileHotRejectsMissingSource 验证源入口缺失时在编译前失败。
func TestCompileHotRejectsMissingSource(t *testing.T) {
	dir, _ := createTestProject(t)
	if err := os.Remove(filepath.Join(dir, filepath.FromSlash(DefaultSource))); err != nil {
		t.Fatalf("Remove(source) error = %v", err)
	}

	if _, err := compileHotWith(context.Background(), dir, "", unexpectedCompile(t)); !errors.Is(err, ErrInvalidSource) {
		t.Fatalf("compileHotWith() error = %v, want %v", err, ErrInvalidSource)
	}
}

// TestCompileHotRejectsCancelledContext 验证预取消不会调用编译器。
func TestCompileHotRejectsCancelledContext(t *testing.T) {
	dir, _ := createTestProject(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := compileHotWith(ctx, dir, "", unexpectedCompile(t)); !errors.Is(err, context.Canceled) {
		t.Fatalf("compileHotWith() error = %v, want context.Canceled", err)
	}
}

// TestCompileHotRejectsNilCompiler 验证内部入口拒绝空编译器。
func TestCompileHotRejectsNilCompiler(t *testing.T) {
	if _, err := compileHotWith(context.Background(), t.TempDir(), "", nil); !errors.Is(err, ErrCompile) {
		t.Fatalf("compileHotWith() error = %v, want %v", err, ErrCompile)
	}
}

// setManifestCapabilities 改写根清单的能力声明，保持其余字段不变。
func setManifestCapabilities(t *testing.T, dir string, capabilities []string) {
	t.Helper()

	path := filepath.Join(dir, manifest.Filename)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(manifest) error = %v", err)
	}
	var m manifest.Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("Unmarshal(manifest) error = %v", err)
	}
	m.Capabilities = capabilities
	data, err = json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent(manifest) error = %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("WriteFile(manifest) error = %v", err)
	}
}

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

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// TestPackValidProject 验证有效项目编译、打包、正式复核和输出替换。
func TestPackValidProject(t *testing.T) {
	dir, _ := createTestProject(t)
	rewriteManifest(t, dir, func(m *manifest.Manifest) { m.Category = "效率工具" })
	outParent := t.TempDir()
	sibling := filepath.Join(outParent, "keep.txt")
	if err := os.WriteFile(sibling, []byte("keep"), 0o644); err != nil {
		t.Fatalf("WriteFile(sibling) error = %v", err)
	}
	output := filepath.Join(outParent, "minimal.nspp")
	bundle := "console.log('compiled');\n"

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

	before := snapshotTree(t, dir)
	packed, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
	if err != nil {
		t.Fatalf("Pack() error = %v", err)
	}
	assertTreeEqual(t, before, snapshotTree(t, dir))
	if packed.ID != testCreateOptions().ID || packed.Entry != defaultEntry || packed.Category != "效率工具" {
		t.Fatalf("Pack() manifest = %+v", packed)
	}

	members := readZipMembers(t, output)
	assertZipNames(t, members, manifest.Filename, defaultEntry)
	if members[defaultEntry] != bundle {
		t.Fatalf("bundle member = %q, want %q", members[defaultEntry], bundle)
	}
	sourceManifest, err := os.ReadFile(filepath.Join(dir, manifest.Filename))
	if err != nil {
		t.Fatalf("ReadFile(manifest) error = %v", err)
	}
	if members[manifest.Filename] != string(sourceManifest) {
		t.Fatalf("packed manifest differs from source manifest")
	}
	prepared, err := install.Prepare(context.Background(), output, t.TempDir(), testPolicy())
	if err != nil {
		t.Fatalf("install.Prepare() error = %v", err)
	}
	t.Cleanup(func() {
		if err := prepared.Close(); err != nil {
			t.Errorf("Prepared.Close() error = %v", err)
		}
	})
	if got := prepared.Manifest().Category; got != "效率工具" {
		t.Fatalf("prepared category = %q, want 效率工具", got)
	}
	if err := prepared.Close(); err != nil {
		t.Fatalf("Prepared.Close() error = %v", err)
	}
	assertNoStaging(t, outParent)

	// 同一路径再次打包应成功替换已有输出，且不影响同级文件。
	if _, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile); err != nil {
		t.Fatalf("second Pack() error = %v", err)
	}
	verifyPackage(t, output)
	if data, err := os.ReadFile(sibling); err != nil || string(data) != "keep" {
		t.Fatalf("sibling file changed: data=%q err=%v", data, err)
	}
	assertNoStaging(t, outParent)
}

// TestPackPreservesPluginNameLiteral 验证 create → pack 后插件名称字面量
// 仍可解析为原值，不会退化成旧的 "AaB" / "AU0001d173" 失真结果。
func TestPackPreservesPluginNameLiteral(t *testing.T) {
	name := "A\x07B <tag>&\"q\" \\ 非BMP:\U0001D173"
	dir := filepath.Join(t.TempDir(), "minimal")
	options := testCreateOptions()
	options.Name = name
	if _, err := Create(context.Background(), dir, options); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	compile := stubCompile(t, func(fsys fs.FS, entry string) (string, error) {
		data, err := fs.ReadFile(fsys, entry)
		if err != nil {
			return "", err
		}

		return string(data), nil
	})

	output := filepath.Join(t.TempDir(), "name.nspp")
	if _, err := packWithCompiler(context.Background(), dir, output,
		PackOptions{Policy: testPolicy()}, compile); err != nil {
		t.Fatalf("Pack() error = %v", err)
	}

	bundle := readZipMembers(t, output)[defaultEntry]
	literal := extractPluginNameLiteral(t, []byte(bundle))
	var got string
	if err := json.Unmarshal([]byte(literal), &got); err != nil {
		t.Fatalf("Unmarshal(pluginName literal %q) error = %v", literal, err)
	}
	if got != name {
		t.Fatalf("packed pluginName = %q, want %q", got, name)
	}
	for _, wrong := range []string{"AaB", "AU0001d173"} {
		if strings.Contains(bundle, wrong) {
			t.Fatalf("packed bundle contains corrupted name fragment %q:\n%s", wrong, bundle)
		}
	}
}

// TestPackDeterministic 验证同一输入的成员顺序与元数据稳定。
func TestPackDeterministic(t *testing.T) {
	dir, _ := createTestProject(t)
	outParent := t.TempDir()
	compile := stubBundle(t, "console.log('stable');\n")

	first := filepath.Join(outParent, "first.nspp")
	second := filepath.Join(outParent, "second.nspp")
	if _, err := packWithCompiler(context.Background(), dir, first, PackOptions{Policy: testPolicy()}, compile); err != nil {
		t.Fatalf("Pack(first) error = %v", err)
	}
	if _, err := packWithCompiler(context.Background(), dir, second, PackOptions{Policy: testPolicy()}, compile); err != nil {
		t.Fatalf("Pack(second) error = %v", err)
	}

	firstData, err := os.ReadFile(first)
	if err != nil {
		t.Fatalf("ReadFile(first) error = %v", err)
	}
	secondData, err := os.ReadFile(second)
	if err != nil {
		t.Fatalf("ReadFile(second) error = %v", err)
	}
	if string(firstData) != string(secondData) {
		t.Fatalf("repeated packaging produced different bytes")
	}
}

// TestPackIconAndResources 验证图标自动收集、资源目录与去重。
func TestPackIconAndResources(t *testing.T) {
	dir, _ := createTestProject(t)
	rewriteManifest(t, dir, func(m *manifest.Manifest) { m.Icon = "assets/icon.png" })
	writeFile(t, dir, "assets/icon.png", "PNG")
	writeFile(t, dir, "data/help.txt", "help")
	writeFile(t, dir, "tools/helper.exe", "MZ-not-executed")
	compile := stubBundle(t, "console.log('assets');\n")

	output := filepath.Join(t.TempDir(), "assets.nspp")
	before := snapshotTree(t, dir)
	if _, err := packWithCompiler(context.Background(), dir, output, PackOptions{
		Resources: []string{"data", "tools/helper.exe", "assets"},
		Policy:    testPolicy(),
	}, compile); err != nil {
		t.Fatalf("Pack() error = %v", err)
	}
	assertTreeEqual(t, before, snapshotTree(t, dir))

	members := readZipMembers(t, output)
	assertZipNames(t, members, manifest.Filename, defaultEntry,
		"assets/icon.png", "data/help.txt", "tools/helper.exe")
	if members["assets/icon.png"] != "PNG" || members["data/help.txt"] != "help" {
		t.Fatalf("resource contents = %+v", members)
	}
	verifyPackage(t, output)
}

// TestPackRejectsBadManifest 验证坏清单和旧 NSGo 版本在编译前拒绝。
func TestPackRejectsBadManifest(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, dir string)
		want   error
	}{
		{
			name: "invalid json",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				writeManifestRaw(t, dir, `{"format":`)
			},
			want: ErrUnsupportedManifest,
		},
		{
			name: "unknown member",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				replaceManifest(t, dir, `"format":`, `"unknown": true,`+"\n  "+`"format":`)
			},
			want: ErrUnsupportedManifest,
		},
		{
			name: "old nsgo",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				replaceManifest(t, dir, `"0.5.0"`, `"0.4.0"`)
			},
			want: ErrUnsupportedNSGo,
		},
		{
			name: "invalid id",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				replaceManifest(t, dir, `"dev.example.minimal"`, `"Bad"`)
			},
			want: ErrUnsupportedManifest,
		},
		{
			name: "category too long",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				replaceManifest(t, dir, `"format":`,
					`"category": "`+strings.Repeat("类", 33)+`", "format":`)
			},
			want: ErrUnsupportedManifest,
		},
		{
			name: "wrong target",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				replaceManifest(t, dir, `"target": "nspark"`, `"target": "other"`)
			},
			want: ErrUnsupportedManifest,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir, _ := createTestProject(t)
			test.mutate(t, dir)
			compile := unusedCompiler(t)

			outParent := t.TempDir()
			output := filepath.Join(outParent, "bad.nspp")
			_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
			if !errors.Is(err, test.want) {
				t.Fatalf("Pack() error = %v, want %v", err, test.want)
			}
			mustNotExist(t, output)
			assertNoStaging(t, outParent)
		})
	}
}

// TestPackCompileFailures 验证编译错误、空 bundle 和缺失源入口。
func TestPackCompileFailures(t *testing.T) {
	t.Run("compiler error", func(t *testing.T) {
		dir, _ := createTestProject(t)
		compile := stubCompile(t, func(fs.FS, string) (string, error) {
			return "", errors.New("syntax error")
		})

		outParent := t.TempDir()
		output := filepath.Join(outParent, "bad.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrCompile) {
			t.Fatalf("Pack() error = %v, want ErrCompile", err)
		}
		mustNotExist(t, output)
		assertNoStaging(t, outParent)
	})

	t.Run("empty bundle", func(t *testing.T) {
		dir, _ := createTestProject(t)
		compile := stubBundle(t, "  \n")

		output := filepath.Join(t.TempDir(), "empty.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrCompile) {
			t.Fatalf("Pack() error = %v, want ErrCompile", err)
		}
		mustNotExist(t, output)
	})

	t.Run("missing source", func(t *testing.T) {
		dir, _ := createTestProject(t)
		if err := os.Remove(filepath.Join(dir, "src", "main.tsx")); err != nil {
			t.Fatalf("Remove(main.tsx) error = %v", err)
		}
		compile := stubBundle(t, "unused")

		output := filepath.Join(t.TempDir(), "missing.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrInvalidSource) {
			t.Fatalf("Pack() error = %v, want ErrInvalidSource", err)
		}
		mustNotExist(t, output)
	})
}

// TestPackResourceValidation 验证资源路径、缺失和生成的包路径冲突。
func TestPackResourceValidation(t *testing.T) {
	dir, _ := createTestProject(t)
	writeFile(t, dir, "data/help.txt", "help")
	writeFile(t, dir, "BUNDLE.JS", "conflict")
	compile := stubBundle(t, "console.log('resources');\n")

	tests := []struct {
		name     string
		resource string
		want     error
	}{
		{name: "empty", resource: "", want: ErrInvalidResource},
		{name: "root", resource: ".", want: ErrInvalidResource},
		{name: "absolute", resource: "/data/help.txt", want: ErrInvalidResource},
		{name: "parent", resource: "../escape.txt", want: ErrInvalidResource},
		{name: "dot segment", resource: "data/../help.txt", want: ErrInvalidResource},
		{name: "empty segment", resource: "data//help.txt", want: ErrInvalidResource},
		{name: "backslash", resource: `data\help.txt`, want: ErrInvalidResource},
		{name: "trailing slash", resource: "data/", want: ErrInvalidResource},
		{name: "missing", resource: "missing.txt", want: ErrMissingResource},
		{name: "manifest conflict", resource: "manifest.json", want: ErrResourceConflict},
		{name: "manifest case conflict", resource: "MANIFEST.JSON", want: ErrResourceConflict},
		{name: "entry case conflict", resource: "BUNDLE.JS", want: ErrResourceConflict},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "bad.nspp")
			_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
				Resources: []string{test.resource},
				Policy:    testPolicy(),
			}, compile)
			if !errors.Is(err, test.want) {
				t.Fatalf("Pack() error = %v, want %v", err, test.want)
			}
			mustNotExist(t, output)
		})
	}
}

// TestPackRejectsSymlinkResource 验证资源目录中的链接被拒绝。
func TestPackRejectsSymlinkResource(t *testing.T) {
	dir, _ := createTestProject(t)
	writeFile(t, dir, "data/help.txt", "help")
	compile := stubBundle(t, "console.log('link');\n")

	target := filepath.Join(dir, "data", "help.txt")
	link := filepath.Join(dir, "data", "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("creating symlink is unavailable: %v", err)
	}

	output := filepath.Join(t.TempDir(), "link.nspp")
	_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
		Resources: []string{"data"},
		Policy:    testPolicy(),
	}, compile)
	if !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("Pack() error = %v, want ErrUnsafePath", err)
	}
	mustNotExist(t, output)
}

// TestPackGeneratedPathConflicts 验证生成清单/bundle 与资源或图标的冲突。
func TestPackGeneratedPathConflicts(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, dir string)
		pack   PackOptions
	}{
		{
			name: "icon equals entry",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				rewriteManifest(t, dir, func(m *manifest.Manifest) { m.Icon = defaultEntry })
			},
		},
		{
			name: "icon equals manifest",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				rewriteManifest(t, dir, func(m *manifest.Manifest) { m.Icon = manifest.Filename })
			},
		},
		{
			name: "resource equals entry",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				writeFile(t, dir, defaultEntry, "conflict")
			},
			pack: PackOptions{Resources: []string{defaultEntry}},
		},
		{
			name: "entry inside resource directory",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				rewriteManifest(t, dir, func(m *manifest.Manifest) { m.Entry = "assets/bundle.js" })
				writeFile(t, dir, "assets/bundle.js", "conflict")
			},
			pack: PackOptions{Resources: []string{"assets"}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir, _ := createTestProject(t)
			test.mutate(t, dir)
			compile := stubBundle(t, "console.log('conflict');\n")
			options := test.pack
			options.Policy = testPolicy()

			output := filepath.Join(t.TempDir(), "conflict.nspp")
			_, err := packWithCompiler(context.Background(), dir, output, options, compile)
			if !errors.Is(err, ErrResourceConflict) {
				t.Fatalf("Pack() error = %v, want ErrResourceConflict", err)
			}
			mustNotExist(t, output)
		})
	}
}

// TestPackLimits 验证资源、清单与归档限额在写入阶段生效。
func TestPackLimits(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*install.Policy)
		setup  func(t *testing.T, dir string)
		pack   PackOptions
	}{
		{
			name:   "file bytes",
			mutate: func(p *install.Policy) { p.Limits.FileBytes = 4 },
		},
		{
			name:   "entries",
			mutate: func(p *install.Policy) { p.Limits.Entries = 1 },
		},
		{
			name:   "total bytes",
			mutate: func(p *install.Policy) { p.Limits.TotalBytes = 4 },
		},
		{
			name:   "manifest bytes",
			mutate: func(p *install.Policy) { p.ManifestBytes = 4 },
		},
		{
			name:   "archive bytes",
			mutate: func(p *install.Policy) { p.Limits.ArchiveBytes = 16 },
		},
		{
			name:   "path bytes",
			mutate: func(p *install.Policy) { p.Limits.PathBytes = 14 },
			setup: func(t *testing.T, dir string) {
				t.Helper()
				writeFile(t, dir, "data/help-long.txt", "help")
			},
			pack: PackOptions{Resources: []string{"data/help-long.txt"}},
		},
		{
			name:   "depth",
			mutate: func(p *install.Policy) { p.Limits.Depth = 1 },
			setup: func(t *testing.T, dir string) {
				t.Helper()
				writeFile(t, dir, "data/help.txt", "help")
			},
			pack: PackOptions{Resources: []string{"data/help.txt"}},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			dir, _ := createTestProject(t)
			if test.setup != nil {
				test.setup(t, dir)
			}
			compile := stubBundle(t, "console.log('limits');\n")

			policy := testPolicy()
			test.mutate(&policy)
			options := test.pack
			options.Policy = policy

			outParent := t.TempDir()
			output := filepath.Join(outParent, "limit.nspp")
			_, err := packWithCompiler(context.Background(), dir, output, options, compile)
			if !errors.Is(err, ErrLimitExceeded) {
				t.Fatalf("Pack() error = %v, want ErrLimitExceeded", err)
			}
			mustNotExist(t, output)
			assertNoStaging(t, outParent)
		})
	}
}

// TestPackCancel 验证预取消与编译后取消都不留下输出或暂存。
func TestPackCancel(t *testing.T) {
	t.Run("pre canceled", func(t *testing.T) {
		dir, _ := createTestProject(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		outParent := t.TempDir()
		output := filepath.Join(outParent, "cancel.nspp")
		_, err := packWithCompiler(ctx, dir, output, PackOptions{Policy: testPolicy()}, unusedCompiler(t))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Pack() error = %v, want context.Canceled", err)
		}
		mustNotExist(t, output)
		assertNoStaging(t, outParent)
	})

	t.Run("during compile", func(t *testing.T) {
		dir, _ := createTestProject(t)
		ctx, cancel := context.WithCancel(context.Background())
		compile := stubCompile(t, func(fs.FS, string) (string, error) {
			cancel()

			return "console.log('late');\n", nil
		})

		outParent := t.TempDir()
		output := filepath.Join(outParent, "cancel.nspp")
		_, err := packWithCompiler(ctx, dir, output, PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Pack() error = %v, want context.Canceled", err)
		}
		mustNotExist(t, output)
		assertNoStaging(t, outParent)
	})
}

// TestPackOutputValidation 验证输出扩展名、父目录与已存在目标。
func TestPackOutputValidation(t *testing.T) {
	dir, _ := createTestProject(t)
	compile := unusedCompiler(t)

	t.Run("wrong extension", func(t *testing.T) {
		output := filepath.Join(t.TempDir(), "bad.zip")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrInvalidOutput) {
			t.Fatalf("Pack() error = %v, want ErrInvalidOutput", err)
		}
	})

	t.Run("empty output", func(t *testing.T) {
		_, err := packWithCompiler(context.Background(), dir, "", PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrInvalidOutput) {
			t.Fatalf("Pack() error = %v, want ErrInvalidOutput", err)
		}
	})

	t.Run("missing parent", func(t *testing.T) {
		output := filepath.Join(t.TempDir(), "missing", "bad.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrInvalidOutput) {
			t.Fatalf("Pack() error = %v, want ErrInvalidOutput", err)
		}
	})

	t.Run("existing directory", func(t *testing.T) {
		parent := t.TempDir()
		output := filepath.Join(parent, "existing.nspp")
		if err := os.Mkdir(output, 0o755); err != nil {
			t.Fatalf("Mkdir(output) error = %v", err)
		}

		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrInvalidOutput) {
			t.Fatalf("Pack() error = %v, want ErrInvalidOutput", err)
		}
	})
}

// TestPackReplacesExistingOutput 验证已有普通文件被新包替换。
func TestPackReplacesExistingOutput(t *testing.T) {
	dir, _ := createTestProject(t)
	parent := t.TempDir()
	output := filepath.Join(parent, "existing.nspp")
	if err := os.WriteFile(output, []byte("old package"), 0o644); err != nil {
		t.Fatalf("WriteFile(output) error = %v", err)
	}

	bundle := "console.log('replacement');\n"
	if _, err := packWithCompiler(context.Background(), dir, output,
		PackOptions{Policy: testPolicy()}, stubBundle(t, bundle)); err != nil {
		t.Fatalf("Pack() error = %v", err)
	}

	members := readZipMembers(t, output)
	if members[defaultEntry] != bundle {
		t.Fatalf("bundle member = %q, want replacement", members[defaultEntry])
	}
	verifyPackage(t, output)
	assertNoStaging(t, parent)
}

// TestPackFailurePreservesExistingOutput 验证打包失败时旧输出不被截断。
func TestPackFailurePreservesExistingOutput(t *testing.T) {
	dir, _ := createTestProject(t)
	parent := t.TempDir()
	output := filepath.Join(parent, "existing.nspp")
	if err := os.WriteFile(output, []byte("keep"), 0o644); err != nil {
		t.Fatalf("WriteFile(output) error = %v", err)
	}

	compile := stubCompile(t, func(fs.FS, string) (string, error) {
		return "", errors.New("compile failed")
	})
	_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
	if !errors.Is(err, ErrCompile) {
		t.Fatalf("Pack() error = %v, want ErrCompile", err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatalf("ReadFile(output) error = %v", err)
	}
	if string(data) != "keep" {
		t.Fatalf("existing output changed to %q", data)
	}
	assertNoStaging(t, parent)
}

// TestPackVerifyRejectsIncompatibleHost 验证正式 Prepare 的兼容性检查。
func TestPackVerifyRejectsIncompatibleHost(t *testing.T) {
	t.Run("host api", func(t *testing.T) {
		dir, _ := createTestProject(t)
		compile := stubBundle(t, "console.log('host');\n")

		policy := testPolicy()
		policy.Host.APIVersion = 2
		outParent := t.TempDir()
		output := filepath.Join(outParent, "host.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: policy}, compile)
		if !errors.Is(err, ErrVerify) || !errors.Is(err, manifest.ErrIncompatibleHostAPI) {
			t.Fatalf("Pack() error = %v, want ErrVerify/ErrIncompatibleHostAPI", err)
		}
		mustNotExist(t, output)
		assertNoStaging(t, outParent)
	})

	t.Run("capability", func(t *testing.T) {
		dir, _ := createTestProject(t)
		rewriteManifest(t, dir, func(m *manifest.Manifest) {
			m.Capabilities = []string{"clipboard.read"}
		})
		compile := stubBundle(t, "console.log('capability');\n")

		outParent := t.TempDir()
		output := filepath.Join(outParent, "capability.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrVerify) || !errors.Is(err, manifest.ErrUnsupportedCapability) {
			t.Fatalf("Pack() error = %v, want ErrVerify/ErrUnsupportedCapability", err)
		}
		mustNotExist(t, output)
		assertNoStaging(t, outParent)
	})
}

// TestPackCustomSource 验证 -source 指定根内其他 TSX 入口。
func TestPackCustomSource(t *testing.T) {
	dir, _ := createTestProject(t)
	writeFile(t, dir, "src/alt.tsx", "export const alt = 1;\n")
	compile := stubCompile(t, func(_ fs.FS, entry string) (string, error) {
		if entry != "src/alt.tsx" {
			t.Errorf("compiler entry = %q, want src/alt.tsx", entry)
		}

		return "console.log('alt');\n", nil
	})

	output := filepath.Join(t.TempDir(), "alt.nspp")
	if _, err := packWithCompiler(context.Background(), dir, output, PackOptions{
		Source: "src/alt.tsx",
		Policy: testPolicy(),
	}, compile); err != nil {
		t.Fatalf("Pack() error = %v", err)
	}
	verifyPackage(t, output)
}

// TestPackInvalidSourcePaths 验证非规范或缺失源入口在编译前拒绝。
func TestPackInvalidSourcePaths(t *testing.T) {
	dir, _ := createTestProject(t)
	compile := unusedCompiler(t)

	tests := []string{".", "/src/main.tsx", "../main.tsx", "src//main.tsx", `src\main.tsx`, "src/missing.tsx", "src/"}
	for _, source := range tests {
		t.Run(source, func(t *testing.T) {
			output := filepath.Join(t.TempDir(), "source.nspp")
			_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
				Source: source,
				Policy: testPolicy(),
			}, compile)
			if !errors.Is(err, ErrInvalidSource) {
				t.Fatalf("Pack(source=%q) error = %v, want ErrInvalidSource", source, err)
			}
			mustNotExist(t, output)
		})
	}
}

// TestPackResourceWalkBounds 验证空目录、深层目录和大量条目都受访问预算约束。
func TestPackResourceWalkBounds(t *testing.T) {
	t.Run("nested empty directories", func(t *testing.T) {
		dir, _ := createTestProject(t)
		if err := os.MkdirAll(filepath.Join(dir, "data", "a", "b", "c"), 0o755); err != nil {
			t.Fatalf("MkdirAll(depth) error = %v", err)
		}
		compile := stubBundle(t, "console.log('depth');\n")

		policy := testPolicy()
		policy.Limits.Depth = 2
		outParent := t.TempDir()
		output := filepath.Join(outParent, "depth.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
			Resources: []string{"data"},
			Policy:    policy,
		}, compile)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Pack() error = %v, want ErrLimitExceeded", err)
		}
		mustNotExist(t, output)
		assertNoStaging(t, outParent)
	})

	t.Run("explicit empty resource root", func(t *testing.T) {
		dir, _ := createTestProject(t)
		if err := os.MkdirAll(filepath.Join(dir, "data", "a", "b", "c"), 0o755); err != nil {
			t.Fatalf("MkdirAll(depth) error = %v", err)
		}
		compile := stubBundle(t, "console.log('depth-root');\n")

		policy := testPolicy()
		policy.Limits.Depth = 2
		output := filepath.Join(t.TempDir(), "depth-root.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
			Resources: []string{"data/a/b/c"},
			Policy:    policy,
		}, compile)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Pack() error = %v, want ErrLimitExceeded", err)
		}
		mustNotExist(t, output)
	})

	t.Run("many empty directories", func(t *testing.T) {
		dir, _ := createTestProject(t)
		for i := range 10 {
			name := filepath.Join(dir, "data", "empty"+string(rune('a'+i)))
			if err := os.MkdirAll(name, 0o755); err != nil {
				t.Fatalf("MkdirAll(%q) error = %v", name, err)
			}
		}
		compile := stubBundle(t, "console.log('entries');\n")

		policy := testPolicy()
		policy.Limits.Entries = 4
		outParent := t.TempDir()
		output := filepath.Join(outParent, "entries.nspp")
		_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
			Resources: []string{"data"},
			Policy:    policy,
		}, compile)
		if !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("Pack() error = %v, want ErrLimitExceeded", err)
		}
		mustNotExist(t, output)
		assertNoStaging(t, outParent)
	})
}

// TestPackSurfacesSwallowedOptionalConfigError 验证 bundler 忽略的可选 nsgo.yaml
// 读取错误仍会由 compileFS 汇总并使打包失败。
func TestPackSurfacesSwallowedOptionalConfigError(t *testing.T) {
	dir, _ := createTestProject(t)
	oversized := make([]byte, maxCompileFileBytes+1)
	if err := os.WriteFile(filepath.Join(dir, "src", "nsgo.yaml"), oversized, 0o644); err != nil {
		t.Fatalf("WriteFile(nsgo.yaml) error = %v", err)
	}
	compile := stubCompile(t, func(fsys fs.FS, entry string) (string, error) {
		// 模拟 bundler.setupScript：读取失败被当作没有配置而忽略。
		if _, err := fs.ReadFile(fsys, "src/nsgo.yaml"); !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("ReadFile(nsgo.yaml) error = %v, want ErrLimitExceeded", err)
		}

		return "console.log('swallowed');\n", nil
	})

	outParent := t.TempDir()
	output := filepath.Join(outParent, "config.nspp")
	_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
	if !errors.Is(err, ErrCompile) || !errors.Is(err, ErrLimitExceeded) {
		t.Fatalf("Pack() error = %v, want ErrCompile/ErrLimitExceeded", err)
	}
	mustNotExist(t, output)
	assertNoStaging(t, outParent)
}

// TestPackSurfacesSwallowedOptionalConfigLink 验证可选 nsgo.yaml 是链接时即使
// 被 bundler 忽略也会拒绝打包。
func TestPackSurfacesSwallowedOptionalConfigLink(t *testing.T) {
	dir, _ := createTestProject(t)
	link := filepath.Join(dir, "src", "nsgo.yaml")
	if err := os.Symlink(filepath.Join(dir, "src", "main.tsx"), link); err != nil {
		t.Skipf("creating symlink is unavailable: %v", err)
	}
	compile := stubCompile(t, func(fsys fs.FS, entry string) (string, error) {
		if _, err := fs.ReadFile(fsys, "src/nsgo.yaml"); !errors.Is(err, ErrUnsafePath) {
			t.Fatalf("ReadFile(nsgo.yaml) error = %v, want ErrUnsafePath", err)
		}

		return "console.log('swallowed-link');\n", nil
	})

	output := filepath.Join(t.TempDir(), "config-link.nspp")
	_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
	if !errors.Is(err, ErrCompile) || !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("Pack() error = %v, want ErrCompile/ErrUnsafePath", err)
	}
	mustNotExist(t, output)
}

// TestPackSurfacesSwallowedDirectoryConfigError 验证可选 nsgo.yaml 是目录时，
// bundler 忽略的目录读取错误仍由 compileFS 汇总并使打包失败。
func TestPackSurfacesSwallowedDirectoryConfigError(t *testing.T) {
	dir, _ := createTestProject(t)
	if err := os.MkdirAll(filepath.Join(dir, "src", "nsgo.yaml"), 0o755); err != nil {
		t.Fatalf("MkdirAll(nsgo.yaml) error = %v", err)
	}
	compile := stubCompile(t, func(fsys fs.FS, entry string) (string, error) {
		// 模拟 bundler.setupScript：忽略读取目录的错误并继续编译。
		_, _ = fs.ReadFile(fsys, "src/nsgo.yaml")

		return "console.log('directory-config');\n", nil
	})

	outParent := t.TempDir()
	output := filepath.Join(outParent, "directory-config.nspp")
	_, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile)
	if !errors.Is(err, ErrCompile) {
		t.Fatalf("Pack() error = %v, want ErrCompile", err)
	}
	mustNotExist(t, output)
	assertNoStaging(t, outParent)
}

// TestPackOptionalConfigMissingIsNotFatal 验证正常探测缺失 nsgo.yaml 不成为错误。
func TestPackOptionalConfigMissingIsNotFatal(t *testing.T) {
	dir, _ := createTestProject(t)
	compile := stubCompile(t, func(fsys fs.FS, entry string) (string, error) {
		if _, err := fs.ReadFile(fsys, "src/nsgo.yaml"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("ReadFile(nsgo.yaml) error = %v, want fs.ErrNotExist", err)
		}

		return "console.log('no-config');\n", nil
	})

	output := filepath.Join(t.TempDir(), "no-config.nspp")
	if _, err := packWithCompiler(context.Background(), dir, output, PackOptions{Policy: testPolicy()}, compile); err != nil {
		t.Fatalf("Pack() error = %v", err)
	}
	verifyPackage(t, output)
}

// TestPackRejectsLinkedPaths 验证项目根与输出父路径的链接组件被拒绝。
func TestPackRejectsLinkedPaths(t *testing.T) {
	dir, _ := createTestProject(t)
	base := t.TempDir()

	// 链接指向项目目录的父目录，使项目根自身是普通目录、链接只出现在祖先。
	projectLink := filepath.Join(base, "project-link")
	if err := os.Symlink(filepath.Dir(dir), projectLink); err != nil {
		t.Skipf("creating symlink is unavailable: %v", err)
	}
	linkedProject := filepath.Join(projectLink, filepath.Base(dir))

	t.Run("project ancestor", func(t *testing.T) {
		output := filepath.Join(t.TempDir(), "linked.nspp")
		_, err := packWithCompiler(context.Background(), linkedProject, output,
			PackOptions{Policy: testPolicy()}, unusedCompiler(t))
		if !errors.Is(err, ErrInvalidTarget) {
			t.Fatalf("Pack() error = %v, want ErrInvalidTarget", err)
		}
		mustNotExist(t, output)
	})

	t.Run("output parent ancestor", func(t *testing.T) {
		realParent := t.TempDir()
		if err := os.Mkdir(filepath.Join(realParent, "sub"), 0o755); err != nil {
			t.Fatalf("Mkdir(sub) error = %v", err)
		}
		linkParent := filepath.Join(base, "output-link")
		if err := os.Symlink(realParent, linkParent); err != nil {
			t.Skipf("creating symlink is unavailable: %v", err)
		}
		output := filepath.Join(linkParent, "sub", "linked.nspp")
		compile := stubBundle(t, "console.log('linked');\n")
		_, err := packWithCompiler(context.Background(), dir, output,
			PackOptions{Policy: testPolicy()}, compile)
		if !errors.Is(err, ErrInvalidOutput) {
			t.Fatalf("Pack() error = %v, want ErrInvalidOutput", err)
		}
		mustNotExist(t, output)
	})
}

// TestPackRejectsSymlinkSource 验证显式源入口是链接时在编译前拒绝。
func TestPackRejectsSymlinkSource(t *testing.T) {
	dir, _ := createTestProject(t)
	link := filepath.Join(dir, "src", "link.tsx")
	if err := os.Symlink(filepath.Join(dir, "src", "main.tsx"), link); err != nil {
		t.Skipf("creating symlink is unavailable: %v", err)
	}

	output := filepath.Join(t.TempDir(), "source-link.nspp")
	_, err := packWithCompiler(context.Background(), dir, output, PackOptions{
		Source: "src/link.tsx",
		Policy: testPolicy(),
	}, unusedCompiler(t))
	if !errors.Is(err, ErrInvalidSource) || !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("Pack() error = %v, want ErrInvalidSource/ErrUnsafePath", err)
	}
	mustNotExist(t, output)
}

// TestValidatePackPolicy 验证正数限额校验保持 ErrInvalidPolicy 分类。
func TestValidatePackPolicy(t *testing.T) {
	if err := validatePackPolicy(testPolicy()); err != nil {
		t.Fatalf("validatePackPolicy(valid) error = %v", err)
	}

	policy := testPolicy()
	policy.Limits.ArchiveBytes = 0
	err := validatePackPolicy(policy)
	if !errors.Is(err, ErrInvalidPolicy) {
		t.Fatalf("validatePackPolicy(zero) error = %v, want ErrInvalidPolicy", err)
	}
	if !strings.Contains(err.Error(), "ArchiveBytes") {
		t.Fatalf("validatePackPolicy(zero) error = %v, want field name", err)
	}
}

// replaceManifest 对项目清单执行一次原始文本替换。
func replaceManifest(t *testing.T, dir, oldText, newText string) {
	t.Helper()

	path := filepath.Join(dir, manifest.Filename)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile(manifest) error = %v", err)
	}
	if !strings.Contains(string(data), oldText) {
		t.Fatalf("manifest does not contain %q", oldText)
	}
	updated := strings.Replace(string(data), oldText, newText, 1)
	if err := os.WriteFile(path, []byte(updated), 0o644); err != nil {
		t.Fatalf("WriteFile(manifest) error = %v", err)
	}
}

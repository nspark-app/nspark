package app

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// launchTestFile 在 dir 下创建测试文件并返回其绝对路径。
func launchTestFile(t *testing.T, dir, name string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("test"), 0o600); err != nil {
		t.Fatalf("WriteFile(%q) error = %v", path, err)
	}

	return path
}

// TestPluginLaunchFilesFiltersArguments 覆盖相对/绝对、大小写扩展、缺失、
// 目录、flag 和非插件包参数。
func TestPluginLaunchFilesFiltersArguments(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	local := launchTestFile(t, dir, "local.nspp")
	upper := launchTestFile(t, dir, "UPPER.NSPP")
	withSpace := launchTestFile(t, dir, "with space.nspp")
	_ = launchTestFile(t, dir, "notes.txt")
	_ = launchTestFile(t, dir, "package.nspp.bak")
	if err := os.Mkdir(filepath.Join(dir, "folder.nspp"), 0o700); err != nil {
		t.Fatalf("Mkdir(folder.nspp) error = %v", err)
	}

	cases := []struct {
		name string
		args []string
		want []string
	}{
		{"relative", []string{"local.nspp"}, []string{local}},
		{"absolute", []string{local}, []string{local}},
		{"upper extension", []string{"UPPER.NSPP"}, []string{upper}},
		{"path with space", []string{"with space.nspp"}, []string{withSpace}},
		{"cleaned relative", []string{"sub/../local.nspp"}, []string{local}},
		{"missing", []string{"missing.nspp"}, nil},
		{"directory", []string{"folder.nspp"}, nil},
		{"non package", []string{"notes.txt", "package.nspp.bak"}, nil},
		{"flags", []string{"-x", "--open", "-"}, nil},
		{"empty", nil, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := pluginLaunchFiles(tc.args)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("pluginLaunchFiles(%v) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}
}

// TestPluginLaunchFilesReturnsEveryPackage 验证多文件全部返回，交由调用方
// 明确拒绝，而不是静默挑选第一个。
func TestPluginLaunchFilesReturnsEveryPackage(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	first := launchTestFile(t, dir, "first.nspp")
	second := launchTestFile(t, dir, "second.NSPP")

	got := pluginLaunchFiles([]string{"first.nspp", "missing.nspp", "second.NSPP"})
	want := []string{first, second}
	if !slices.Equal(got, want) {
		t.Fatalf("pluginLaunchFiles() = %v, want %v", got, want)
	}
}

// TestPluginLaunchFilesIgnoresSymlink 验证链接本身不是普通文件；缺少创建
// 符号链接权限时明确跳过。
func TestPluginLaunchFilesIgnoresSymlink(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	_ = launchTestFile(t, dir, "real.nspp")
	link := filepath.Join(dir, "link.nspp")
	if err := os.Symlink(filepath.Join(dir, "real.nspp"), link); err != nil {
		t.Skipf("创建符号链接权限缺失: %v", err)
	}

	if got := pluginLaunchFiles([]string{"link.nspp"}); len(got) != 0 {
		t.Fatalf("pluginLaunchFiles(link) = %v, want empty", got)
	}
}

package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// testManifestJSON 生成一份合法的最小清单，可选附带能力声明。
func testManifestJSON(capabilities ...string) string {
	manifest := map[string]any{
		"format":         "nspark-plugin",
		"formatVersion":  1,
		"target":         "nspark",
		"id":             "dev.example.check",
		"name":           "Check Fixture",
		"version":        "1.0.0",
		"entry":          "bundle.js",
		"hostApiVersion": 1,
		"runtime":        map[string]any{"nsgo": "0.5.0"},
	}
	if len(capabilities) > 0 {
		manifest["capabilities"] = capabilities
	}

	data, err := json.Marshal(manifest)
	if err != nil {
		panic(err)
	}

	return string(data)
}

// writeTestPackage 用普通小 ZIP 构造本地夹具，不执行其中任何内容。
func writeTestPackage(t *testing.T, files map[string]string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "fixture.nspp")
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("创建测试包失败: %v", err)
	}

	writer := zip.NewWriter(file)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatalf("创建 ZIP 条目 %q 失败: %v", name, err)
		}
		if _, err := io.WriteString(entry, files[name]); err != nil {
			t.Fatalf("写入 ZIP 条目 %q 失败: %v", name, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("关闭 ZIP writer 失败: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("关闭测试包失败: %v", err)
	}

	return path
}

// validTestPackage 返回包含合法清单和入口的最小包。
func validTestPackage(t *testing.T) string {
	t.Helper()

	return writeTestPackage(t, map[string]string{
		"manifest.json": testManifestJSON(),
		"bundle.js":     "console.log('ok')",
	})
}

// writeRawFile 写入任意原始字节，用于构造非 ZIP 输入。
func writeRawFile(t *testing.T, data []byte) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "raw.nspp")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("写入原始测试文件失败: %v", err)
	}

	return path
}

// TestRunCheckSuccess 验证合法包直接调用实际 install.Prepare 后退出 0。
func TestRunCheckSuccess(t *testing.T) {
	pkg := validTestPackage(t)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{
		"check", "-host-api", "1", "-nsgo", "0.5.0", pkg,
	}, &stdout, &stderr)

	if code != exitOK {
		t.Fatalf("run() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
	if !strings.Contains(stdout.String(), "校验通过") {
		t.Fatalf("stdout = %q, want 校验通过", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestRunCheckReleaseTag(t *testing.T) {
	const version = "1.0.0-rc.1+Build.7"
	filename := writeTestPackage(t, map[string]string{
		"manifest.json": strings.Replace(testManifestJSON(), `"1.0.0"`, `"`+version+`"`, 1),
		"bundle.js":     "console.log('ok')",
	})
	for _, test := range []struct {
		tag  string
		code int
	}{
		{"v" + version, exitOK},
		{version, exitFailure},
		{"v1.0.0", exitFailure},
		{"v1.0.0-rc.1+build.7", exitFailure},
		{"v1.0.0-rc.1+Build.8", exitFailure},
		{"v" + version + "\n", exitFailure},
		{"", exitUsage},
		{"  ", exitUsage},
	} {
		t.Run(test.tag, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"check", "-host-api", "1", "-nsgo", "0.5.0", "-release-tag", test.tag, filename}
			code := run(t.Context(), args, &stdout, &stderr)
			if code != test.code || (stdout.Len() > 0) != (code == exitOK) || (stderr.Len() > 0) != (code != exitOK) {
				t.Fatalf("code=%d, stdout=%q, stderr=%q", code, stdout.String(), stderr.String())
			}
			if code == exitFailure && (!strings.Contains(stderr.String(), "v"+version) || strings.Count(stderr.String(), "\n") != 1) {
				t.Fatalf("unexpected mismatch diagnostic: %q", stderr.String())
			}
		})
	}
}

// TestRunCheckCategory 验证 check 使用同一清单校验并把分类完整交给安装准备结果。
func TestRunCheckCategory(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		category string
		wantCode int
	}{
		{name: "empty", wantCode: exitOK},
		{name: "published category", category: "效率工具", wantCode: exitOK},
		{name: "custom category", category: "我的专属分类", wantCode: exitOK},
		{name: "32 unicode characters", category: strings.Repeat("𠮷", 32), wantCode: exitOK},
		{name: "33 unicode characters", category: strings.Repeat("𠮷", 33), wantCode: exitFailure},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			m, err := manifest.Parse([]byte(testManifestJSON()))
			if err != nil {
				t.Fatalf("Parse() error = %v", err)
			}
			m.Category = tt.category
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			pkg := writeTestPackage(t, map[string]string{
				manifest.Filename: string(data),
				"bundle.js":       "not executed",
			})
			prepare := func(ctx context.Context, filename, parent string, policy install.Policy) (preparedPackage, error) {
				prepared, err := install.Prepare(ctx, filename, parent, policy)
				if prepared == nil {
					return nil, err
				}
				if err == nil && prepared.Manifest().Category != tt.category {
					t.Errorf("prepared category = %q, want %q", prepared.Manifest().Category, tt.category)
				}
				return prepared, err
			}

			var stdout, stderr bytes.Buffer
			code := runCheckWithPrepare(t.Context(), []string{
				"-host-api", "1", "-nsgo", "0.5.0", pkg,
			}, prepare, &stdout, &stderr)
			if code != tt.wantCode {
				t.Fatalf("runCheckWithPrepare() = %d, want %d; stderr: %q", code, tt.wantCode, stderr.String())
			}
			if code != exitOK && (stdout.Len() != 0 || !strings.Contains(stderr.String(), "category")) {
				t.Fatalf("invalid category output = %q / %q", stdout.String(), stderr.String())
			}
		})
	}
}

// TestRunCheckRejectsInvalidPackages 覆盖结构、清单、路径与兼容性拒绝路径。
func TestRunCheckRejectsInvalidPackages(t *testing.T) {
	notZip := writeRawFile(t, []byte("not a zip"))
	badManifest := writeTestPackage(t, map[string]string{
		"manifest.json": `{"format":"nspark-plugin"}`,
		"bundle.js":     "x",
	})
	pathTraversal := writeTestPackage(t, map[string]string{
		"manifest.json": testManifestJSON(),
		"../evil.js":    "x",
	})
	missingManifest := writeTestPackage(t, map[string]string{
		"bundle.js": "x",
	})

	tests := []struct {
		name    string
		pkg     string
		hostAPI string
	}{
		{name: "非 ZIP 文件", pkg: notZip, hostAPI: "1"},
		{name: "清单不合法", pkg: badManifest, hostAPI: "1"},
		{name: "路径穿越条目", pkg: pathTraversal, hostAPI: "1"},
		{name: "缺少清单", pkg: missingManifest, hostAPI: "1"},
		{name: "宿主 API 不兼容", pkg: validTestPackage(t), hostAPI: "2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{
				"check", "-host-api", tt.hostAPI, "-nsgo", "0.5.0", tt.pkg,
			}, &stdout, &stderr)

			if code != exitFailure {
				t.Fatalf("run() = %d, want %d; stdout: %q; stderr: %q", code, exitFailure, stdout.String(), stderr.String())
			}
			if stderr.Len() == 0 {
				t.Fatal("拒绝路径必须向 stderr 说明原因")
			}
		})
	}
}

// TestPrepareInstallDoesNotReturnTypedNil 验证真实准备失败时没有待释放对象。
func TestPrepareInstallDoesNotReturnTypedNil(t *testing.T) {
	parent := t.TempDir()
	prepared, err := prepareInstall(context.Background(), validTestPackage(t), parent, newDevPolicy(2, "0.5.0", nil))
	if !errors.Is(err, manifest.ErrIncompatibleHostAPI) || prepared != nil {
		t.Fatalf("prepareInstall() = (%v, %v), want (nil, ErrIncompatibleHostAPI)", prepared, err)
	}
	assertDirEmpty(t, parent)
}

// TestCheckPackageWithCanceledContext 验证取消请求同样回收真实流程的临时目录。
func TestCheckPackageWithCanceledContext(t *testing.T) {
	base := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var stdout bytes.Buffer
	err := checkPackageIn(ctx, checkOptions{
		filename:       validTestPackage(t),
		hostAPIVersion: 1,
		nsgoVersion:    "0.5.0",
	}, prepareInstall, &stdout, base)
	if !errors.Is(err, context.Canceled) || stdout.Len() != 0 {
		t.Fatalf("checkPackageIn() error = %v, output = %q; want context.Canceled and no output", err, stdout.String())
	}
	assertDirEmpty(t, base)
}

// TestRunCheckCapabilitySupport 验证能力支持集默认为空，只有显式声明才通过。
func TestRunCheckCapabilitySupport(t *testing.T) {
	pkg := writeTestPackage(t, map[string]string{
		"manifest.json": testManifestJSON("network"),
		"bundle.js":     "x",
	})

	tests := []struct {
		name string
		args []string
		want int
	}{
		{
			name: "默认能力集为空时拒绝",
			args: []string{"check", "-host-api", "1", "-nsgo", "0.5.0", pkg},
			want: exitFailure,
		},
		{
			name: "显式声明能力后通过",
			args: []string{"check", "-host-api", "1", "-nsgo", "0.5.0", "-capability", "network", pkg},
			want: exitOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(context.Background(), tt.args, &stdout, &stderr)

			if got != tt.want {
				t.Fatalf("run() = %d, want %d; stdout: %q; stderr: %q", got, tt.want, stdout.String(), stderr.String())
			}
		})
	}
}

// TestRunCheckUsageErrors 验证参数与用法错误统一退出 2。
func TestRunCheckUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "缺少文件参数", args: []string{"check"}},
		{name: "缺少 host-api", args: []string{"check", "-nsgo", "0.5.0", "fixture.nspp"}},
		{name: "host-api 为 0", args: []string{"check", "-host-api", "0", "-nsgo", "0.5.0", "fixture.nspp"}},
		{name: "缺少 nsgo", args: []string{"check", "-host-api", "1", "fixture.nspp"}},
		{name: "多个文件参数", args: []string{"check", "-host-api", "1", "-nsgo", "0.5.0", "a.nspp", "b.nspp"}},
		{name: "未知选项", args: []string{"check", "-unknown"}},
		{name: "非法 host-api", args: []string{"check", "-host-api", "abc", "-nsgo", "0.5.0", "fixture.nspp"}},
		{name: "空能力名", args: []string{"check", "-host-api", "1", "-nsgo", "0.5.0", "-capability", "", "fixture.nspp"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			got := run(context.Background(), tt.args, &stdout, &stderr)

			if got != exitUsage {
				t.Fatalf("run() = %d, want %d; stdout: %q; stderr: %q", got, exitUsage, stdout.String(), stderr.String())
			}
			if stderr.Len() == 0 {
				t.Fatal("用法错误必须向 stderr 输出说明")
			}
		})
	}
}

// TestRunCheckHelp 验证帮助可发现且退出 0。
func TestRunCheckHelp(t *testing.T) {
	for _, args := range [][]string{{"check", "-h"}, {"check", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), args, &stdout, &stderr)

			if code != exitOK {
				t.Fatalf("run(%v) = %d, want %d", args, code, exitOK)
			}
			combined := stdout.String() + stderr.String()
			for _, want := range []string{"-host-api", "-nsgo", "-capability", "-release-tag", "退出码"} {
				if !strings.Contains(combined, want) {
					t.Fatalf("帮助缺少 %q: %q", want, combined)
				}
			}
		})
	}
}

// TestNewDevPolicy 验证开发校验资源上限与宿主参数。
func TestNewDevPolicy(t *testing.T) {
	capabilities := []string{"clipboard.read", "network"}
	policy := newDevPolicy(7, "1.2.3", capabilities)

	checks := []struct {
		name string
		got  uint64
		want uint64
	}{
		{name: "ArchiveBytes", got: uint64(policy.Limits.ArchiveBytes), want: 256 << 20},
		{name: "DirectoryReadBytes", got: uint64(policy.Limits.DirectoryReadBytes), want: 8 << 20},
		{name: "Entries", got: uint64(policy.Limits.Entries), want: 4096},
		{name: "PathBytes", got: uint64(policy.Limits.PathBytes), want: 512},
		{name: "Depth", got: uint64(policy.Limits.Depth), want: 20},
		{name: "FileBytes", got: uint64(policy.Limits.FileBytes), want: 128 << 20},
		{name: "TotalBytes", got: uint64(policy.Limits.TotalBytes), want: 512 << 20},
		{name: "CompressionRatio", got: policy.Limits.CompressionRatio, want: 1000},
		{name: "ManifestBytes", got: uint64(policy.ManifestBytes), want: 256 << 10},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Errorf("%s = %d, want %d", check.name, check.got, check.want)
		}
	}

	if policy.Host.APIVersion != 7 {
		t.Errorf("Host.APIVersion = %d, want 7", policy.Host.APIVersion)
	}
	if policy.Host.NSGoVersion != "1.2.3" {
		t.Errorf("Host.NSGoVersion = %q, want %q", policy.Host.NSGoVersion, "1.2.3")
	}
	if !slices.Equal(policy.Host.Capabilities, capabilities) {
		t.Errorf("Host.Capabilities = %v, want %v", policy.Host.Capabilities, capabilities)
	}

	// 策略不得与调用者切片共享底层数组。
	capabilities[0] = "changed"
	if policy.Host.Capabilities[0] != "clipboard.read" {
		t.Errorf("Host.Capabilities 与调用者切片共享底层数组: %v", policy.Host.Capabilities)
	}
}

// TestNewDevPolicyDefaultCapabilities 验证未显式声明时能力集为空。
func TestNewDevPolicyDefaultCapabilities(t *testing.T) {
	policy := newDevPolicy(1, "0.5.0", nil)
	if len(policy.Host.Capabilities) != 0 {
		t.Fatalf("Host.Capabilities = %v, want empty", policy.Host.Capabilities)
	}
}

// fakePrepared 记录释放行为，用于验证清理顺序与错误传达。
type fakePrepared struct {
	parent               string
	closed               bool
	parentExistedAtClose bool
	closeErr             error
}

func (*fakePrepared) Manifest() manifest.Manifest {
	return manifest.Manifest{Version: "1.0.0"}
}

// Close 实现 preparedPackage，并记录父目录在关闭时是否仍然存在。
func (p *fakePrepared) Close() error {
	p.closed = true
	_, err := os.Stat(p.parent)
	p.parentExistedAtClose = err == nil

	return p.closeErr
}

// failingWriter 模拟写入校验结果失败。
type failingWriter struct{}

// Write 总是返回错误。
func (failingWriter) Write([]byte) (int, error) {
	return 0, errors.New("write boom")
}

func TestCheckPackageReleasesOnTagMismatch(t *testing.T) {
	base := t.TempDir()
	prepared := &fakePrepared{closeErr: errors.New("close failed")}
	prepare := func(_ context.Context, _, parent string, _ install.Policy) (preparedPackage, error) {
		prepared.parent = parent
		return prepared, nil
	}
	var stdout bytes.Buffer
	err := checkPackageIn(t.Context(), checkOptions{releaseTag: "v2.0.0"}, prepare, &stdout, base)
	if !errors.Is(err, prepared.closeErr) || !strings.Contains(err.Error(), "v1.0.0") || stdout.Len() != 0 {
		t.Fatalf("tag mismatch: err=%v, stdout=%q", err, stdout.String())
	}
	if _, err := os.Stat(prepared.parent); !os.IsNotExist(err) || !prepared.parentExistedAtClose {
		t.Fatalf("temporary directory cleanup: err=%v, prepared=%+v", err, prepared)
	}
}

// TestCheckPackageReleasesBeforeRemovingParent 验证创建父目录、先 Close 再删除。
func TestCheckPackageReleasesBeforeRemovingParent(t *testing.T) {
	base := t.TempDir()
	var prepared *fakePrepared

	prepare := func(_ context.Context, filename, stagingParent string, _ install.Policy) (preparedPackage, error) {
		if filename != "fixture.nspp" {
			t.Errorf("filename = %q, want %q", filename, "fixture.nspp")
		}
		info, err := os.Stat(stagingParent)
		if err != nil {
			t.Errorf("调用 Prepare 前临时父目录不存在: %v", err)
		} else if !info.IsDir() {
			t.Errorf("临时父目录不是目录: %s", stagingParent)
		}
		prepared = &fakePrepared{parent: stagingParent}

		return prepared, nil
	}

	var stdout bytes.Buffer
	if err := checkPackageIn(context.Background(), checkOptions{
		filename:       "fixture.nspp",
		hostAPIVersion: 1,
		nsgoVersion:    "0.5.0",
	}, prepare, &stdout, base); err != nil {
		t.Fatalf("checkPackageIn() error = %v", err)
	}

	if prepared == nil || !prepared.closed {
		t.Fatal("准备结果未被关闭")
	}
	if !prepared.parentExistedAtClose {
		t.Fatal("父目录在 Close 之前已被删除")
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		t.Fatalf("读取临时基目录失败: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("临时父目录未被清理: %v", entries)
	}
	if !strings.Contains(stdout.String(), "校验通过") {
		t.Fatalf("stdout = %q, want 校验通过", stdout.String())
	}
}

// TestCheckPackageRemovesParentOnPrepareError 验证准备失败时仍清理父目录并传达原因。
func TestCheckPackageRemovesParentOnPrepareError(t *testing.T) {
	base := t.TempDir()
	prepare := func(_ context.Context, _, _ string, _ install.Policy) (preparedPackage, error) {
		return nil, errors.New("boom")
	}

	err := checkPackageIn(context.Background(), checkOptions{
		filename:       "fixture.nspp",
		hostAPIVersion: 1,
		nsgoVersion:    "0.5.0",
	}, prepare, io.Discard, base)

	if err == nil {
		t.Fatal("checkPackageIn() error = nil, want error")
	}
	for _, want := range []string{"校验插件包失败", "boom"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want substring %q", err.Error(), want)
		}
	}
	assertDirEmpty(t, base)
}

// TestCheckPackageReleasesOwnerOnPrepareError 验证失败非 nil owner 不会被检查流程忽略。
func TestCheckPackageReleasesOwnerOnPrepareError(t *testing.T) {
	base := t.TempDir()
	prepareErr := errors.New("injected prepare error")
	var owner *fakePrepared
	prepare := func(_ context.Context, _, stagingParent string, _ install.Policy) (preparedPackage, error) {
		owner = &fakePrepared{parent: stagingParent}
		return owner, prepareErr
	}
	var output bytes.Buffer
	err := checkPackageIn(context.Background(), checkOptions{
		filename: "fixture.nspp", hostAPIVersion: 1, nsgoVersion: "0.5.0",
	}, prepare, &output, base)
	if !errors.Is(err, prepareErr) || owner == nil || !owner.closed || !owner.parentExistedAtClose {
		t.Fatalf("准备失败资源未按顺序释放: owner=%+v error=%v", owner, err)
	}
	if output.Len() != 0 {
		t.Fatalf("准备失败却报告成功: %q", output.String())
	}
	assertDirEmpty(t, base)
}

// TestCheckPackageReportsCloseError 验证关闭失败会传达，且仍尝试删除父目录。
func TestCheckPackageReportsCloseError(t *testing.T) {
	base := t.TempDir()
	prepare := func(_ context.Context, _, stagingParent string, _ install.Policy) (preparedPackage, error) {
		return &fakePrepared{parent: stagingParent, closeErr: errors.New("close boom")}, nil
	}

	err := checkPackageIn(context.Background(), checkOptions{
		filename:       "fixture.nspp",
		hostAPIVersion: 1,
		nsgoVersion:    "0.5.0",
	}, prepare, io.Discard, base)

	if err == nil {
		t.Fatal("checkPackageIn() error = nil, want error")
	}
	for _, want := range []string{"关闭准备结果失败", "close boom"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want substring %q", err.Error(), want)
		}
	}
	assertDirEmpty(t, base)
}

// TestCheckPackageReportsOutputError 验证结果写入失败会传达，且清理已完成。
func TestCheckPackageReportsOutputError(t *testing.T) {
	base := t.TempDir()
	prepare := func(_ context.Context, _, stagingParent string, _ install.Policy) (preparedPackage, error) {
		return &fakePrepared{parent: stagingParent}, nil
	}

	err := checkPackageIn(context.Background(), checkOptions{
		filename:       "fixture.nspp",
		hostAPIVersion: 1,
		nsgoVersion:    "0.5.0",
	}, prepare, failingWriter{}, base)

	if err == nil {
		t.Fatal("checkPackageIn() error = nil, want error")
	}
	if !strings.Contains(err.Error(), "写入校验结果失败") {
		t.Fatalf("error = %q, want substring %q", err.Error(), "写入校验结果失败")
	}
	assertDirEmpty(t, base)
}

// TestRunCheckAddsDeadline 验证准备流程收到明确期限。
func TestRunCheckAddsDeadline(t *testing.T) {
	var hasDeadline bool
	prepare := func(ctx context.Context, _, stagingParent string, _ install.Policy) (preparedPackage, error) {
		_, hasDeadline = ctx.Deadline()
		return &fakePrepared{parent: stagingParent}, nil
	}

	var stdout, stderr bytes.Buffer
	code := runCheckWithPrepare(context.Background(), []string{
		"-host-api", "1", "-nsgo", "0.5.0", "fixture.nspp",
	}, prepare, &stdout, &stderr)

	if code != exitOK {
		t.Fatalf("runCheckWithPrepare() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
	if !hasDeadline {
		t.Fatal("准备流程没有收到明确期限")
	}
}

// TestRunCheckPropagatesCancellation 验证根 context 取消会传给准备流程。
func TestRunCheckPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var gotErr error
	prepare := func(ctx context.Context, _, _ string, _ install.Policy) (preparedPackage, error) {
		gotErr = ctx.Err()
		return nil, gotErr
	}

	var stdout, stderr bytes.Buffer
	code := runCheckWithPrepare(ctx, []string{
		"-host-api", "1", "-nsgo", "0.5.0", "fixture.nspp",
	}, prepare, &stdout, &stderr)

	if code != exitFailure {
		t.Fatalf("runCheckWithPrepare() = %d, want %d", code, exitFailure)
	}
	if !errors.Is(gotErr, context.Canceled) {
		t.Fatalf("准备流程 context 错误 = %v, want context.Canceled", gotErr)
	}
	if stderr.Len() == 0 {
		t.Fatal("取消失败必须向 stderr 说明原因")
	}
}

// TestRunCheckPassesPolicy 验证参数解析结果完整传入准备策略。
func TestRunCheckPassesPolicy(t *testing.T) {
	var got install.Policy
	prepare := func(_ context.Context, _, stagingParent string, policy install.Policy) (preparedPackage, error) {
		got = policy
		return &fakePrepared{parent: stagingParent}, nil
	}

	var stdout, stderr bytes.Buffer
	code := runCheckWithPrepare(context.Background(), []string{
		"-host-api", "3", "-nsgo", "1.2.3",
		"-capability", "clipboard.read", "-capability", "network", "fixture.nspp",
	}, prepare, &stdout, &stderr)

	if code != exitOK {
		t.Fatalf("runCheckWithPrepare() = %d, want %d; stderr: %q", code, exitOK, stderr.String())
	}
	if got.Host.APIVersion != 3 {
		t.Errorf("Host.APIVersion = %d, want 3", got.Host.APIVersion)
	}
	if got.Host.NSGoVersion != "1.2.3" {
		t.Errorf("Host.NSGoVersion = %q, want %q", got.Host.NSGoVersion, "1.2.3")
	}
	if !slices.Equal(got.Host.Capabilities, []string{"clipboard.read", "network"}) {
		t.Errorf("Host.Capabilities = %v, want %v", got.Host.Capabilities, []string{"clipboard.read", "network"})
	}
}

// TestSanitizeTerminal 验证控制字符被转义、普通文本与换行保留。
func TestSanitizeTerminal(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "保留普通文本", in: "插件 manifest", want: "插件 manifest"},
		{name: "保留换行", in: "a\nb", want: "a\nb"},
		{name: "转义 ESC", in: "a\x1bb", want: `a\u001bb`},
		{name: "转义 C1 控制字符", in: "a\u009bb", want: `a\u009bb`},
		{name: "替换非法 UTF-8", in: string([]byte{0xff}), want: "�"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sanitizeTerminal(tt.in); got != tt.want {
				t.Fatalf("sanitizeTerminal(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// assertDirEmpty 断言目录存在且为空。
func assertDirEmpty(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取目录 %q 失败: %v", dir, err)
	}
	if len(entries) != 0 {
		t.Fatalf("目录 %q 未清理: %v", dir, entries)
	}
}

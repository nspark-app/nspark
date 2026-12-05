//go:build windows

package windows

import (
	"bytes"
	"context"
	"encoding/base64"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unsafe"

	win "golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/search"
)

// IShellLinkW / IPersistFile 在测试中生成快捷方式时用到的虚表下标。
const (
	testShellLinkSetWorkingDirectory = 9
	testShellLinkSetIconLocation     = 17
	testShellLinkSetPath             = 20
	testPersistFileSave              = 6
)

func TestApplicationIconsPreservesOrderAndCopy(t *testing.T) {
	t.Parallel()

	entries := []search.Entry{
		{ID: "setting:display", Title: "显示设置", Target: "ms-settings:display", Kind: search.Setting},
		{ID: "app:relative", Title: "Relative", Target: `relative.txt`, Kind: search.Application},
		{ID: "app:missing", Title: "Missing", Target: filepath.Join(t.TempDir(), "missing.lnk"), Kind: search.Application},
	}

	got := ApplicationIcons(t.Context(), entries)
	if len(got) != len(entries) {
		t.Fatalf("ApplicationIcons() returned %d entries, want %d", len(got), len(entries))
	}
	for i := range entries {
		if got[i].ID != entries[i].ID || got[i].Title != entries[i].Title || got[i].Target != entries[i].Target {
			t.Errorf("entry %d = %+v, want ID/Title/Target from %+v", i, got[i], entries[i])
		}
	}

	// 修改返回值不应影响调用方切片，证明返回的是副本。
	got[0].Title = "changed"
	if entries[0].Title != "显示设置" {
		t.Errorf("ApplicationIcons() returned a slice sharing the input backing array")
	}
}

func TestApplicationIconsCancellationKeepsEntries(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	const existing = "data:image/png;base64,AA=="
	entries := []search.Entry{
		{
			ID: "app:existing", Title: "Existing", Kind: search.Application,
			Target: filepath.Join(t.TempDir(), "existing.lnk"), IconDataURI: existing,
		},
		{
			ID: "app:pending", Title: "Pending", Kind: search.Application,
			Target: filepath.Join(t.TempDir(), "pending.lnk"),
		},
	}

	got := ApplicationIcons(ctx, entries)
	if len(got) != len(entries) {
		t.Fatalf("ApplicationIcons() returned %d entries, want %d", len(got), len(entries))
	}
	if got[0].IconDataURI != existing {
		t.Errorf("existing IconDataURI = %q, want %q", got[0].IconDataURI, existing)
	}
	if got[1].IconDataURI != "" {
		t.Errorf("pending IconDataURI = %q, want empty after cancellation", got[1].IconDataURI)
	}
}

func TestApplicationIconsIgnoresNonShortcuts(t *testing.T) {
	t.Parallel()

	entries := []search.Entry{
		{ID: "setting:display", Title: "显示设置", Target: "ms-settings:display", Kind: search.Setting, Icon: "laptop"},
		{ID: "app:notes", Title: "Notes", Target: filepath.Join(t.TempDir(), "notes.txt"), Kind: search.Application},
	}

	got := ApplicationIcons(t.Context(), entries)
	if len(got) != len(entries) {
		t.Fatalf("ApplicationIcons() returned %d entries, want %d", len(got), len(entries))
	}
	for i := range entries {
		if got[i].IconDataURI != "" {
			t.Errorf("entry %q IconDataURI = %q, want empty", got[i].ID, got[i].IconDataURI)
		}
	}
}

func TestLocalRegularFileRejectsUnsafePaths(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "sample.lnk")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "local regular file", path: file, want: true},
		{name: "unc backslashes", path: `\\server\share\sample.lnk`, want: false},
		{name: "unc forward slashes", path: `//server/share/sample.lnk`, want: false},
		{name: "device path", path: `\\?\C:\Windows\notepad.exe`, want: false},
		{name: "relative path", path: `relative\sample.lnk`, want: false},
		{name: "directory", path: t.TempDir(), want: false},
		{name: "missing parent", path: filepath.Join(t.TempDir(), "missing", "sample.lnk"), want: false},
		{name: "empty path", path: "", want: false},
		{name: "alternate data stream", path: file + ":stream", want: false},
		{name: "dot segment", path: filepath.Dir(file) + `\.\` + filepath.Base(file), want: false},
		{name: "duplicate separator", path: filepath.Dir(file) + `\\` + filepath.Base(file), want: false},
		{name: "trailing dot", path: file + ".", want: false},
		{name: "forward slashes", path: strings.ReplaceAll(file, `\`, `/`), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isLocalRegularFile(tt.path); got != tt.want {
				t.Errorf("isLocalRegularFile(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestLocalRegularFileRejectsOfflineParent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "sample.exe")
	if err := os.WriteFile(file, []byte("marker"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !isLocalRegularFile(file) {
		t.Fatal("isLocalRegularFile() rejected a plain local file before setting attributes")
	}

	setOfflineAttribute(t, dir)

	if isLocalRegularFile(file) {
		t.Errorf("isLocalRegularFile(%q) = true for a file under an offline directory", file)
	}
}

func TestLocalRegularFileRejectsOfflineLeaf(t *testing.T) {
	t.Parallel()

	file := filepath.Join(t.TempDir(), "sample.exe")
	if err := os.WriteFile(file, []byte("marker"), 0o600); err != nil {
		t.Fatal(err)
	}

	setOfflineAttribute(t, file)

	if isLocalRegularFile(file) {
		t.Errorf("isLocalRegularFile(%q) = true for an offline file", file)
	}
}

func TestIsDirectDiskVolume(t *testing.T) {
	t.Parallel()

	for target, want := range map[string]bool{
		`\Device\HarddiskVolume3`: true,
		`\Device\HarddiskVolume`:  false,
		`\??\C:\LocalFixture`:     false,
		`\Device\VolumeOther`:     false,
	} {
		if got := isDirectDiskVolume(target); got != want {
			t.Errorf("isDirectDiskVolume(%q) = %v, want %v", target, got, want)
		}
	}
}

func TestIsCanonicalLocalPathRejectsRewrites(t *testing.T) {
	t.Parallel()

	// 只验证路径本身，不要求文件存在。
	base := filepath.Join(t.TempDir(), "sample.exe")
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "canonical", path: base, want: true},
		{name: "relative", path: `sample.exe`, want: false},
		{name: "empty", path: "", want: false},
		{name: "dot segment", path: filepath.Dir(base) + `\.\` + filepath.Base(base), want: false},
		{name: "duplicate separator", path: filepath.Dir(base) + `\\` + filepath.Base(base), want: false},
		{name: "trailing separator", path: base + `\`, want: false},
		{name: "trailing dot", path: base + ".", want: false},
		{name: "data stream", path: base + ":stream", want: false},
		{name: "forward slash", path: strings.ReplaceAll(base, `\`, `/`), want: false},
		{name: "unc", path: `\\server\share\sample.exe`, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isCanonicalLocalPath(tt.path); got != tt.want {
				t.Errorf("isCanonicalLocalPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}

func TestAcceptableLocalComponentRejectsSpecialAttributes(t *testing.T) {
	t.Parallel()

	// 用构造的属性标记覆盖重解析点、离线和按需回填分支，不创建真实的重解析点。
	tests := []struct {
		name  string
		attrs uint32
		leaf  bool
		want  bool
	}{
		{name: "directory", attrs: win.FILE_ATTRIBUTE_DIRECTORY, leaf: false, want: true},
		{name: "regular file", attrs: 0, leaf: true, want: true},
		{name: "reparse directory", attrs: win.FILE_ATTRIBUTE_DIRECTORY | win.FILE_ATTRIBUTE_REPARSE_POINT, leaf: false, want: false},
		{name: "offline directory", attrs: win.FILE_ATTRIBUTE_DIRECTORY | win.FILE_ATTRIBUTE_OFFLINE, leaf: false, want: false},
		{name: "recall on open", attrs: win.FILE_ATTRIBUTE_RECALL_ON_OPEN, leaf: true, want: false},
		{name: "recall on data access", attrs: win.FILE_ATTRIBUTE_RECALL_ON_DATA_ACCESS, leaf: true, want: false},
		{name: "reparse leaf", attrs: win.FILE_ATTRIBUTE_REPARSE_POINT, leaf: true, want: false},
		{name: "file where directory expected", attrs: 0, leaf: false, want: false},
		{name: "directory where file expected", attrs: win.FILE_ATTRIBUTE_DIRECTORY, leaf: true, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := isAcceptableLocalComponent(tt.attrs, tt.leaf); got != tt.want {
				t.Errorf("isAcceptableLocalComponent(0x%x, leaf=%v) = %v, want %v", tt.attrs, tt.leaf, got, tt.want)
			}
		})
	}
}

func TestLocalIconSourceRejectsShortcutItself(t *testing.T) {
	t.Parallel()

	shortcut := filepath.Join(t.TempDir(), "self.lnk")
	if err := os.WriteFile(shortcut, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if path, ok := localIconSource(shortcut); ok {
		t.Errorf("localIconSource(%q) = %q, true; want rejection of a .lnk source", shortcut, path)
	}
}

func TestLocalIconSourceLimitsResourceTypes(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tests := []struct {
		name string
		file string
		want bool
	}{
		{name: "executable", file: "app.exe", want: true},
		{name: "library", file: "icons.dll", want: true},
		{name: "icon file", file: "app.ico", want: true},
		{name: "control panel", file: "app.cpl", want: true},
		{name: "screen saver", file: "app.scr", want: true},
		{name: "activex control", file: "app.ocx", want: true},
		{name: "text", file: "notes.txt", want: false},
		{name: "shortcut", file: "app.lnk", want: false},
		{name: "data stream", file: "app.exe:stream", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(dir, tt.file)
			// 数据流不是可创建的普通文件；其余类型只写普通标记数据。
			if !strings.Contains(tt.file, ":") {
				if err := os.WriteFile(path, []byte("marker"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, ok := localIconSource(path)
			if ok != tt.want {
				t.Errorf("localIconSource(%q) = (%q, %v), want ok=%v", path, got, ok, tt.want)
			}
			if ok && got != path {
				t.Errorf("localIconSource(%q) = %q; want the same canonical path passed to the icon API", path, got)
			}
		})
	}
}

func TestIconConverterExtractsSystemExecutable(t *testing.T) {
	t.Parallel()

	executable := fixedSystemExecutable(t)
	scope := newCOMScope()
	if scope == nil {
		t.Skip("COM is unavailable")
	}
	defer scope.close()

	converter := newIconConverter()
	if converter == nil {
		t.Skip("GDI is unavailable")
	}
	defer converter.close()

	uri := converter.dataURI(executable, 0)
	if uri == "" {
		t.Fatalf("dataURI(%q, 0) is empty", executable)
	}
	data := decodeIconDataURI(t, uri)
	assertPNGSize(t, data, iconEdge, iconEdge)
	// 旧式图标用掩码恢复透明度，错误处理会把整个图标变成全透明。
	assertPNGHasOpaquePixels(t, data)
}

func TestApplicationIconsExtractsShortcutIcon(t *testing.T) {
	t.Parallel()

	target := fixedSystemExecutable(t)
	shortcut := filepath.Join(t.TempDir(), "Regression - Shortcut.lnk")
	createTestShortcut(t, shortcut, target)

	entries := []search.Entry{{
		ID: "app:regression", Title: "Regression", Target: shortcut, Kind: search.Application,
	}}
	got := ApplicationIcons(t.Context(), entries)
	if len(got) != 1 {
		t.Fatalf("ApplicationIcons() returned %d entries, want 1", len(got))
	}
	if got[0].ID != entries[0].ID || got[0].Title != entries[0].Title || got[0].Target != entries[0].Target {
		t.Errorf("entry = %+v, want ID/Title/Target from %+v", got[0], entries[0])
	}
	if got[0].IconDataURI == "" {
		t.Fatalf("ApplicationIcons() left IconDataURI empty for a regular local shortcut")
	}
	assertPNGSize(t, decodeIconDataURI(t, got[0].IconDataURI), iconEdge, iconEdge)
}

func TestApplicationIconsBrokenShortcutKeepsEntry(t *testing.T) {
	t.Parallel()

	shortcut := filepath.Join(t.TempDir(), "Broken.lnk")
	if err := os.WriteFile(shortcut, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	entries := []search.Entry{{
		ID: "app:broken", Title: "Broken", Target: shortcut, Kind: search.Application,
	}}
	got := ApplicationIcons(t.Context(), entries)
	if len(got) != 1 {
		t.Fatalf("ApplicationIcons() returned %d entries, want 1", len(got))
	}
	if got[0].ID != entries[0].ID || got[0].Target != entries[0].Target {
		t.Errorf("entry = %+v, want the original entry preserved", got[0])
	}
	if got[0].IconDataURI != "" {
		t.Errorf("IconDataURI = %q, want empty for an unreadable shortcut", got[0].IconDataURI)
	}
}

func TestApplicationIconsUsesCachedIconSource(t *testing.T) {
	t.Parallel()

	// 使用独立的临时来源，避免与其他并行测试共享同一个缓存键。
	target := filepath.Join(t.TempDir(), "dummy.exe")
	if err := os.WriteFile(target, []byte("not an executable"), 0o600); err != nil {
		t.Fatal(err)
	}
	shortcut := filepath.Join(t.TempDir(), "Cached - Shortcut.lnk")
	createTestShortcut(t, shortcut, target)

	// 预先写入成功缓存，命中时不应再提取目标文件的图标。
	const sentinel = "data:image/png;base64,Y2FjaGVk"
	rememberIconDataURI(iconSource{path: target, index: 0}, sentinel)

	entries := []search.Entry{{
		ID: "app:cached", Title: "Cached", Target: shortcut, Kind: search.Application,
	}}
	got := ApplicationIcons(t.Context(), entries)
	if len(got) != 1 {
		t.Fatalf("ApplicationIcons() returned %d entries, want 1", len(got))
	}
	if got[0].IconDataURI != sentinel {
		t.Errorf("IconDataURI = %q, want the cached %q", got[0].IconDataURI, sentinel)
	}
}

func TestIconSourceCacheRemembersFailures(t *testing.T) {
	t.Parallel()

	source := iconSource{path: filepath.Join(t.TempDir(), "missing.dll"), index: 2}
	if _, ok := cachedIconDataURI(source); ok {
		t.Fatal("cachedIconDataURI() unexpectedly had an entry for a new source")
	}
	rememberIconDataURI(source, "")
	uri, ok := cachedIconDataURI(source)
	if !ok {
		t.Fatal("cachedIconDataURI() did not remember the failed source")
	}
	if uri != "" {
		t.Fatalf("cachedIconDataURI() = %q, want empty cached failure", uri)
	}
}

// setOfflineAttribute 给临时路径设置 FILE_ATTRIBUTE_OFFLINE 标记，并在测试结束时
// 恢复原属性。文件系统不支持时跳过，避免把环境差异当成实现失败。
func setOfflineAttribute(t *testing.T, path string) {
	t.Helper()

	name, err := win.UTF16PtrFromString(path)
	if err != nil {
		t.Fatalf("encode %q: %v", path, err)
	}
	original, err := win.GetFileAttributes(name)
	if err != nil {
		t.Fatalf("GetFileAttributes(%q): %v", path, err)
	}
	t.Cleanup(func() {
		if err := win.SetFileAttributes(name, original); err != nil {
			t.Logf("restore attributes of %q: %v", path, err)
		}
	})
	if err := win.SetFileAttributes(name, original|win.FILE_ATTRIBUTE_OFFLINE); err != nil {
		t.Skipf("cannot set FILE_ATTRIBUTE_OFFLINE on %q: %v", path, err)
	}
	attrs, err := win.GetFileAttributes(name)
	if err != nil {
		t.Fatalf("GetFileAttributes(%q) after set: %v", path, err)
	}
	if attrs&win.FILE_ATTRIBUTE_OFFLINE == 0 {
		t.Skipf("FILE_ATTRIBUTE_OFFLINE did not stick on %q", path)
	}
}

// fixedSystemExecutable 返回一个固定的本机系统可执行文件，避免依赖真实开始菜单。
func fixedSystemExecutable(t *testing.T) string {
	t.Helper()

	root := os.Getenv("SystemRoot")
	if root == "" {
		t.Skip("SystemRoot is not set")
	}
	for _, parts := range [][]string{
		{"System32", "notepad.exe"},
		{"System32", "shell32.dll"},
		{"explorer.exe"},
	} {
		path := filepath.Join(append([]string{root}, parts...)...)
		if isLocalRegularFile(path) {
			return path
		}
	}
	t.Skip("no fixed local system executable available")
	return ""
}

// createTestShortcut 用 IShellLinkW/IPersistFile 在临时目录生成常规本机快捷方式。
// 只写临时文件，不修改开始菜单，也不启动目标。
func createTestShortcut(t *testing.T, shortcut, target string) {
	t.Helper()

	scope := newCOMScope()
	if scope == nil {
		t.Skip("COM is unavailable")
	}
	defer scope.close()

	link, persist := newShellLink()
	if link == nil {
		t.Fatalf("newShellLink() failed")
	}
	defer link.release()
	defer persist.release()

	setString := func(method int, value string) {
		t.Helper()
		encoded, err := win.UTF16PtrFromString(value)
		if err != nil {
			t.Fatalf("encode %q: %v", value, err)
		}
		if hr := link.call(method, uintptr(unsafe.Pointer(encoded))); failedHR(hr) {
			t.Fatalf("IShellLinkW method %d failed: HRESULT 0x%08x", method, uint32(hr))
		}
		runtime.KeepAlive(encoded)
	}
	setString(testShellLinkSetPath, target)
	setString(testShellLinkSetWorkingDirectory, filepath.Dir(target))

	icon, err := win.UTF16PtrFromString(target)
	if err != nil {
		t.Fatalf("encode icon path: %v", err)
	}
	if hr := link.call(testShellLinkSetIconLocation, uintptr(unsafe.Pointer(icon)), 0); failedHR(hr) {
		t.Fatalf("SetIconLocation failed: HRESULT 0x%08x", uint32(hr))
	}
	runtime.KeepAlive(icon)

	path, err := win.UTF16PtrFromString(shortcut)
	if err != nil {
		t.Fatalf("encode shortcut path: %v", err)
	}
	if hr := persist.call(testPersistFileSave, uintptr(unsafe.Pointer(path)), 1); failedHR(hr) {
		t.Fatalf("IPersistFile.Save failed: HRESULT 0x%08x", uint32(hr))
	}
	runtime.KeepAlive(path)

	info, err := os.Lstat(shortcut)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("shortcut was not written as a regular file: %v", err)
	}
}

// decodeIconDataURI 校验前缀并解码 PNG 字节。
func decodeIconDataURI(t *testing.T, uri string) []byte {
	t.Helper()

	const prefix = "data:image/png;base64,"
	if !strings.HasPrefix(uri, prefix) {
		t.Fatalf("icon data URI = %.40q, want the PNG data URI prefix", uri)
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, prefix))
	if err != nil {
		t.Fatalf("decode icon data URI: %v", err)
	}
	return data
}

// assertPNGSize 校验 PNG 可以解码且尺寸符合界面期望。
func assertPNGSize(t *testing.T, data []byte, width, height int) {
	t.Helper()

	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode PNG: %v", err)
	}
	if config.Width != width || config.Height != height {
		t.Errorf("icon size = %dx%d, want %dx%d", config.Width, config.Height, width, height)
	}
}

// assertPNGHasOpaquePixels 确保图标没有因为透明度处理错误而整体消失。
func assertPNGHasOpaquePixels(t *testing.T, data []byte) {
	t.Helper()

	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("decode PNG: %v", err)
	}
	bounds := img.Bounds()
	opaque := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			if _, _, _, alpha := img.At(x, y).RGBA(); alpha > 0 {
				opaque++
			}
		}
	}
	if opaque == 0 {
		t.Error("icon PNG is fully transparent")
	}
}

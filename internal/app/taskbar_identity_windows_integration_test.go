//go:build windows && integration

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx/bundler"
	"golang.org/x/sys/windows"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
)

// 同一次分离使用真实安装记录与测试自编译的 TSX 入口，检查标题栏、HWND 和正文状态。
func TestNativeDetachedPluginIcon(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生插件窗口")
	}
	root := test.TempDir()
	record := pluginSearchRecord(test, runnerTestID, true)
	record.Manifest.Icon = "icon.png"
	bundle, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(counterPluginSource)}}, "main.tsx")
	if err != nil {
		test.Fatal(err)
	}
	writeUIPluginInstallation(test, root, record, bundle)
	uri := listTestMarketIcon(test)
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:image/png;base64,"))
	if err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, record.Directory, record.Manifest.Icon), data, 0o600); err != nil {
		test.Fatal(err)
	}
	var refresh func()
	harness := startDetachHarnessWithSettings(test, func(owner *core.Scope, host *launcherHost) {
		host.app.pluginLookup, host.app.pluginSessions = nil, nil
		host.app.pluginInstall = installflow.Options{
			Policy: installflow.DefaultPolicy(),
			OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
				return install.OpenStore(ctx, root)
			},
		}
		host.settings, _, refresh, host.installer, _ = pluginSettingsOptions(test.Context(), owner,
			host.app.pluginInstall, nil, host.showSettings, nil, host.openPlugin, host.closePlugin)
	})
	harness.app.Post(refresh)
	harness.app.WaitUntil(3*time.Second, func() bool { return len(harness.host.installer.Snapshot().Records) == 1 })
	panel := harness.host.current.panel
	surface := windowSurfaces(harness.app)[0]
	surface.Type("id:launcher-query", "timestamp")
	surface.WaitFor("role:option 时间工具", 3*time.Second)
	surface.Press("role:option 时间工具")
	surface.WaitFor("id:plugin-ui-value", 5*time.Second)
	surface.Press("id:plugin-ui-add")
	surface.WaitFor("text:1", time.Second)
	handle := taskbarTestNativeHandle(test, harness.app, panel.view)
	sendMessage := windows.NewLazySystemDLL("user32.dll").NewProc("SendMessageW")
	readIcon := func(kind uintptr) uintptr {
		const wmGetIcon = 0x007f
		icon, _, _ := sendMessage.Call(handle, wmGetIcon, kind, 0)
		return icon
	}
	before := [2]uintptr{readIcon(0), readIcon(1)}
	harness.detachWindow(test, surface, false)
	surface.WaitUntil(3*time.Second, func() bool {
		return surface.Find("id:plugin-detached-header-icon").Image.Source.URI == uri
	})
	if taskbarTestNativeHandle(test, harness.app, panel.view) != handle {
		test.Fatal("分离后窗口句柄改变")
	}
	for kind, initial := range before {
		if icon := readIcon(uintptr(kind)); icon == 0 || icon == initial {
			test.Errorf("窗口图标 %d 未替换，原值 %d，当前值 %d", kind, initial, icon)
		}
	}
	if got := surface.Find("id:plugin-ui-value").Text; got != "1" {
		test.Fatalf("分离后计数器值为 %q", got)
	}
	surface.Press("id:plugin-ui-add")
	surface.WaitUntil(time.Second, func() bool { return surface.Find("id:plugin-ui-value").Text == "2" })
	surface.Key("Escape")
	harness.app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(harness.app)) == 0 })
}

// TestNativePluginTaskbarIdentityRetriesWriteFailure 验证临时失败重试及最终错误诊断。
func TestNativePluginTaskbarIdentityRetriesWriteFailure(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生插件窗口")
	}
	for _, scenario := range []struct {
		name           string
		failures       int32
		wantAttempts   int32
		wantDiagnostic bool
	}{
		{name: "短暂失败后成功", failures: 2, wantAttempts: 3},
		{name: "达到重试上限", failures: 6, wantAttempts: 6, wantDiagnostic: true},
	} {
		test.Run(scenario.name, func(test *testing.T) {
			harness := startDetachHarness(test)
			var attempts atomic.Int32
			var output bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&output, nil))
			harness.app.Post(func() {
				applyPluginTaskbarIdentityWithSetter(harness.host.current.panel,
					runnerTestID, logger, func(handle uintptr, id string) error {
						if handle == 0 || id != pluginAppUserModelID(runnerTestID) {
							test.Errorf("身份写入参数错误：HWND=%d, AUMID=%q", handle, id)
						}
						if attempts.Add(1) <= scenario.failures {
							return errors.New("temporary property store failure")
						}
						return nil
					}, nil)
			})
			harness.app.Settle()
			for range 5 {
				harness.app.Advance(120 * time.Millisecond)
				harness.app.Settle()
			}
			if got := attempts.Load(); got != scenario.wantAttempts {
				test.Fatalf("身份写入次数 = %d，期望 %d", got, scenario.wantAttempts)
			}
			if got := strings.Contains(output.String(), "set plugin taskbar identity"); got != scenario.wantDiagnostic {
				test.Fatalf("最终错误诊断 = %v，期望 %v；日志 %q", got, scenario.wantDiagnostic, output.String())
			}
		})
	}
}

// 关闭独立窗口应立即取消图标读取和身份重试，宿主继续常驻。
func TestNativeTaskbarIconLifetime(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生插件窗口")
	}
	harness := startDetachHarness(test)
	instance := harness.host.current
	session, surface := harness.openPlugin(test, core.Text{TestID: "fake-plugin", Content: "图标生命周期"})
	harness.detachWindow(test, surface, false)
	var writes, reads atomic.Int32
	finished := make(chan error, 1)
	harness.app.Post(func() {
		applyPluginTaskbarIdentityWithSetter(instance.panel, runnerTestID, nil,
			func(uintptr, string) error {
				writes.Add(1)
				return errors.New("temporary failure")
			}, func(ctx context.Context) (string, error) {
				reads.Add(1)
				<-ctx.Done()
				finished <- ctx.Err()
				return "", ctx.Err()
			})
	})
	harness.app.WaitUntil(time.Second, func() bool { return reads.Load() == 1 })
	harness.app.Advance(120 * time.Millisecond)
	harness.app.Settle()
	if writes.Load() != 2 || reads.Load() != 1 {
		test.Fatalf("重试后身份写入 %d 次，图标读取 %d 次", writes.Load(), reads.Load())
	}
	harness.app.Post(func() { harness.host.closePlugin(runnerTestID) })
	harness.app.Settle()
	requireSessionClosed(test, session)
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			test.Fatalf("图标读取取消原因 = %v", err)
		}
	case <-time.After(2 * time.Second):
		test.Fatal("关闭插件窗口后图标读取未取消")
	}
	harness.app.Advance(time.Second)
	harness.app.Settle()
	if writes.Load() != 2 || reads.Load() != 1 || harness.host.cx.Disposed() {
		test.Fatal("窗口关闭后仍在重试或宿主已退出")
	}
}

// TestNativePluginTaskbarIdentity 验证正式分离接线后的真实 HWND 属性，
// 不将 AppUserModelID 相同或不同当作任务栏视觉分组已验收。
func TestNativePluginTaskbarIdentity(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生插件窗口")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ole32 := windows.NewLazySystemDLL("ole32.dll")
	result, _, _ := ole32.NewProc("CoInitializeEx").Call(0, 2)
	if int32(result) < 0 {
		test.Fatalf("初始化属性读取线程：HRESULT 0x%08X", uint32(result))
	}
	defer ole32.NewProc("CoUninitialize").Call()

	const otherID = "dev.fixture.other"
	first := pluginSearchRecord(test, runnerTestID, true)
	other := pluginSearchRecord(test, otherID, true)
	harness := startDetachHarnessWithSettings(test, func(_ *core.Scope, host *launcherHost) {
		host.app.pluginLookup = func(id string) (catalog.Record, bool) {
			switch id {
			case runnerTestID:
				return first.Clone(), true
			case otherID:
				return other.Clone(), true
			default:
				return catalog.Record{}, false
			}
		}
	})
	var handles []uintptr
	var identities []string
	for _, pluginID := range []string{runnerTestID, runnerTestID, otherID} {
		harness.app.Post(harness.host.focus)
		harness.app.Settle()
		instance := harness.host.current
		var surface *nsgotest.Surface
		for _, candidate := range windowSurfaces(harness.app) {
			if candidate.Exists("id:launcher-query") {
				surface = candidate
				break
			}
		}
		if surface == nil {
			test.Fatal("没有找到新建的启动器窗口")
		}
		handle := taskbarTestNativeHandle(test, harness.app, instance.panel.view)
		if identity := readTaskbarTestIdentity(test, handle); identity != "" {
			test.Fatalf("新启动器继承了插件任务栏身份：%q", identity)
		}
		session := newFakePluginSessionNode(core.Text{TestID: "fake-plugin", Content: pluginID})
		harness.sessions <- session
		var openErr error
		harness.app.Post(func() { openErr = harness.host.openPlugin(pluginID) })
		harness.app.Settle()
		if openErr != nil {
			test.Fatal(openErr)
		}
		surface.WaitFor("id:fake-plugin", 3*time.Second)
		if identity := readTaskbarTestIdentity(test, handle); identity != "" {
			test.Fatalf("内嵌插件提前设置了独立身份：%q", identity)
		}
		harness.detachWindow(test, surface, false)
		if detached := taskbarTestNativeHandle(test, harness.app, instance.panel.view); detached != handle {
			test.Fatal("分离替换了原生窗口句柄")
		}
		want := pluginAppUserModelID(pluginID)
		surface.WaitUntil(2*time.Second, func() bool { return readTaskbarTestIdentity(test, handle) == want })
		handles = append(handles, handle)
		identities = append(identities, want)
		for index, previous := range handles {
			if actual := readTaskbarTestIdentity(test, previous); actual != identities[index] {
				test.Fatalf("分离其他实例改写了已有窗口身份：%q，期望 %q", actual, identities[index])
			}
		}
		requireNotClosed(test, session)
	}
	if handles[0] == handles[1] || identities[0] != identities[1] || identities[0] == identities[2] {
		test.Fatal("同插件多窗口身份或不同插件隔离不符合预期")
	}
	if len(windowSurfaces(harness.app)) != 3 {
		test.Fatal("分离没有保留三个独立插件窗口")
	}
}

func taskbarTestNativeHandle(test *testing.T, app *nsgotest.App, view *core.Scope) uintptr {
	test.Helper()
	var handle desktop.NativeHandle
	var available bool
	app.Post(func() { handle, available = desktop.NativeWindow(view) })
	app.Settle()
	if !available || handle.Kind != core.NativeHandleWin32 || handle.Handle == 0 {
		test.Fatal("没有取得测试窗口的 Win32 句柄")
	}
	return handle.Handle
}

// 只读 Windows 公开属性；测试不调用生产设置函数构造待验收结果。
func readTaskbarTestIdentity(test *testing.T, handle uintptr) string {
	test.Helper()
	interfaceID := windows.GUID{Data1: 0x886D8EEB, Data2: 0x8CF2, Data3: 0x4446,
		Data4: [8]byte{0x8D, 0x02, 0xCD, 0xBA, 0x1D, 0xBD, 0xCF, 0x99}}
	key := struct {
		format windows.GUID
		id     uint32
	}{windows.GUID{Data1: 0x9F4C2855, Data2: 0x9F79, Data3: 0x4B39,
		Data4: [8]byte{0xA8, 0xD0, 0xE1, 0xD4, 0x2D, 0xE1, 0xD5, 0xF3}}, 5}
	var store unsafe.Pointer
	result, _, _ := windows.NewLazySystemDLL("shell32.dll").NewProc("SHGetPropertyStoreForWindow").Call(
		handle, uintptr(unsafe.Pointer(&interfaceID)), uintptr(unsafe.Pointer(&store)))
	if int32(result) < 0 || store == nil {
		test.Fatalf("获取窗口属性：HRESULT 0x%08X", uint32(result))
	}
	vtable := *(*[8]uintptr)(*(*unsafe.Pointer)(store))
	defer syscall.SyscallN(vtable[2], uintptr(store))
	var value struct {
		kind     uint16
		reserved [3]uint16
		text     *uint16
		padding  uintptr
	}
	result, _, _ = syscall.SyscallN(vtable[5], uintptr(store), uintptr(unsafe.Pointer(&key)), uintptr(unsafe.Pointer(&value)))
	defer windows.NewLazySystemDLL("ole32.dll").NewProc("PropVariantClear").Call(uintptr(unsafe.Pointer(&value)))
	if int32(result) < 0 {
		test.Fatalf("读取窗口身份：HRESULT 0x%08X", uint32(result))
	}
	if value.kind == 0 {
		return ""
	}
	if value.kind != 31 || value.text == nil {
		test.Fatalf("窗口身份类型无效：%d", value.kind)
	}
	return windows.UTF16PtrToString(value.text)
}

//go:build windows && integration

package settings

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"golang.org/x/sys/windows"
)

const (
	fileDialogWMSetText = 0x000C
	fileDialogWMGetText = 0x000D
	fileDialogWMCommand = 0x0111
	fileDialogOK        = 1
	fileDialogCancel    = 2
)

type unsupportedFileDialogError struct{ class string }

func (err *unsupportedFileDialogError) Error() string {
	return "系统文件框被替换为 " + err.class + "；当前测试只驱动标准 Win32 文件框，不修改系统替换配置"
}

type nativeSettingsFiles struct {
	app     *nsgotest.App
	surface *nsgotest.Surface
	owner   windows.HWND
	root    string
}

// startNativeSettingsFiles 只使用隔离 KV 和测试临时目录；文件服务不设置 nsgotest hook。
func startNativeSettingsFiles(test *testing.T, options Options, section string, seed map[string]string) *nativeSettingsFiles {
	test.Helper()
	if nsgotest.Target() != "windows" || os.Getenv("NSPARK_TEST_FILE_DIALOGS") != "1" {
		test.Skip("需通过 nsgo test -target windows 运行，并设置 NSPARK_TEST_FILE_DIALOGS=1 允许系统文件框")
	}
	harness := &nativeSettingsFiles{root: test.TempDir()}
	var panel *desktop.Window
	harness.app = nsgotest.StartApp(test, func(scope *core.Scope) {
		options.Section = core.NewSignal(scope, section)
		panel = openSettingsTestContent(test, scope, Content(scope, options))
	}, testDesktopEnvironment(), nsgotest.Storage(seed),
		nsgotest.UpdaterState(core.UpdaterState{Managed: core.UpdaterUnavailable}))
	harness.surface = settingsTestSurface(test, harness.app)
	var handle desktop.NativeHandle
	harness.app.Post(func() { handle, _ = panel.NativeHandle() })
	harness.app.Settle()
	if handle.Kind != desktop.NativeHandleWin32 || handle.Handle == 0 {
		test.Fatal("测试 panel 尚无 Win32 句柄")
	}
	harness.owner = windows.HWND(handle.Handle)
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(harness.owner, &pid); err != nil || pid != uint32(os.Getpid()) {
		test.Fatal("测试 panel 不属于当前进程")
	}
	return harness
}

// fileDialog 在触发动作前启动有界应答，避免系统模态循环阻塞测试步骤。
// 空文件名表示取消；否则仅允许临时目录的直接子文件，失败时只关闭本 panel 的对话框。
func (harness *nativeSettingsFiles) fileDialog(test *testing.T, name string, trigger func()) string {
	test.Helper()
	path := ""
	if name != "" {
		if !filepath.IsLocal(name) || filepath.Base(name) != name {
			test.Fatal("文件框测试拒绝临时目录之外的路径")
		}
		path = filepath.Join(harness.root, name)
		if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() || err != nil && !errors.Is(err, os.ErrNotExist) {
			test.Fatal("文件框测试只允许普通文件或新的保存目标")
		}
	}
	ctx, cancel := context.WithTimeout(test.Context(), 10*time.Second)
	done := make(chan error, 1)
	go func() { done <- answerNativeSettingsFileDialog(ctx, harness.owner, path); close(done) }()
	defer func() {
		cancel()
		<-done
	}()
	trigger()
	var answerErr error
	harness.surface.WaitUntil(12*time.Second, func() bool {
		select {
		case answerErr = <-done:
			return true
		default:
			return false
		}
	})
	if err := answerErr; err != nil {
		var unsupported *unsupportedFileDialogError
		if errors.As(err, &unsupported) {
			test.Skip(err)
		}
		test.Logf("文件服务记录：保存=%d，选择=%d", len(harness.app.Saves), len(harness.app.FilePicks))
		for _, selector := range []string{"id:app-settings-backup-status", "id:app-settings-about-diagnostics-status"} {
			if harness.surface.Exists(selector) {
				test.Logf("%s: %s", selector, harness.surface.Find(selector).Text)
			}
		}
		test.Fatalf("系统文件框交互失败：%v", err)
	}
	harness.app.Settle()
	return path
}

func answerNativeSettingsFileDialog(ctx context.Context, owner windows.HWND, path string) error {
	user32 := windows.NewLazySystemDLL("user32.dll")
	postMessage := user32.NewProc("PostMessageW")
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	var dialog uintptr
	defer func() {
		if current, _ := findNativeSettingsFileDialog(owner); current != 0 {
			postMessage.Call(current, fileDialogWMCommand, fileDialogCancel, 0)
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("等待系统文件框完成：%w", err)
		}
		current, err := findNativeSettingsFileDialog(owner)
		if err != nil {
			return err
		}
		if dialog != 0 && current != dialog {
			return nil
		}
		if dialog == 0 && current != 0 {
			ready := path == ""
			if !ready {
				ready, err = fillNativeSettingsFileDialog(current, path)
				if err != nil {
					dialog = current
					return err
				}
			}
			if ready {
				dialog = current
				command := uintptr(fileDialogCancel)
				if path != "" {
					command = fileDialogOK
				}
				if ok, _, callErr := postMessage.Call(dialog, fileDialogWMCommand, command, 0); ok == 0 {
					return fmt.Errorf("应答文件框：%w", callErr)
				}
			}
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

// findNativeSettingsFileDialog 不按标题猜测窗口，只接受当前进程 panel 的直接 owner 链。
// 替换文件框可能在其他进程，明确报告环境限制，绝不向它发送未经验证的控件命令。
func findNativeSettingsFileDialog(owner windows.HWND) (uintptr, error) {
	user32 := windows.NewLazySystemDLL("user32.dll")
	findWindow := user32.NewProc("FindWindowExW")
	getOwner := user32.NewProc("GetWindow")
	for previous := uintptr(0); ; {
		candidate, _, _ := findWindow.Call(0, previous, 0, 0)
		if candidate == 0 {
			return 0, nil
		}
		previous = candidate
		parent, _, _ := getOwner.Call(candidate, 4)
		if parent != uintptr(owner) || !windows.IsWindowVisible(windows.HWND(candidate)) {
			continue
		}
		var pid uint32
		if _, err := windows.GetWindowThreadProcessId(windows.HWND(candidate), &pid); err != nil {
			return 0, err
		}
		var name [128]uint16
		if _, err := windows.GetClassName(windows.HWND(candidate), &name[0], int32(len(name))); err != nil {
			return 0, err
		}
		class := windows.UTF16ToString(name[:])
		if pid != uint32(os.Getpid()) {
			return 0, &unsupportedFileDialogError{class: class}
		}
		if class == "#32770" {
			return candidate, nil
		}
	}
}

func fillNativeSettingsFileDialog(dialog uintptr, path string) (bool, error) {
	user32 := windows.NewLazySystemDLL("user32.dll")
	field, _, _ := user32.NewProc("GetDlgItem").Call(dialog, 0x47C)
	if field == 0 {
		thread, err := windows.GetWindowThreadProcessId(windows.HWND(dialog), nil)
		info := windows.GUIThreadInfo{Size: uint32(unsafe.Sizeof(windows.GUIThreadInfo{}))}
		if err == nil && windows.GetGUIThreadInfo(thread, &info) == nil {
			field = uintptr(info.Focus)
		}
	}
	child, _, _ := user32.NewProc("IsChild").Call(dialog, field)
	if field == 0 || child == 0 {
		return false, nil
	}
	var fieldClass [64]uint16
	if _, err := windows.GetClassName(windows.HWND(field), &fieldClass[0], int32(len(fieldClass))); err != nil {
		return false, err
	}
	switch windows.UTF16ToString(fieldClass[:]) {
	case "Edit", "ComboBox", "ComboBoxEx32":
	default:
		return false, nil
	}
	text, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return false, err
	}
	sendMessage := user32.NewProc("SendMessageTimeoutW")
	var result uintptr
	ok, _, callErr := sendMessage.Call(field, fileDialogWMSetText, 0, uintptr(unsafe.Pointer(text)),
		2, 1000, uintptr(unsafe.Pointer(&result)))
	if ok == 0 || result == 0 {
		return false, fmt.Errorf("填写文件名：%v", callErr)
	}
	buffer := make([]uint16, len(path)*2+1)
	ok, _, callErr = sendMessage.Call(field, fileDialogWMGetText, uintptr(len(buffer)), uintptr(unsafe.Pointer(&buffer[0])),
		2, 1000, uintptr(unsafe.Pointer(&result)))
	if ok == 0 || windows.UTF16ToString(buffer) != path {
		return false, fmt.Errorf("文件名未匹配隔离目标：%v", callErr)
	}
	return true, nil
}

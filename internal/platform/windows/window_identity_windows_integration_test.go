//go:build windows && integration

package windows

import (
	"image"
	"runtime"
	"syscall"
	"testing"
	"unsafe"

	systemwindows "golang.org/x/sys/windows"
)

// TestWindowIconFromPNGRoundTrip 验证 PNG 解码后的大、小窗口图标都已交给 HWND。
func TestWindowIconFromPNGRoundTrip(test *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	handle := createIdentityTestWindow(test)
	test.Cleanup(func() { user32.NewProc("DestroyWindow").Call(handle) })

	prepared, err := DecodeWindowIcon(windowIconPNG(test, image.Pt(512, 512)))
	if err != nil {
		test.Fatal(err)
	}
	release, err := prepared.Apply(handle)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() {
		if release != nil {
			release()
		}
	})
	runtime.GC()
	for _, iconType := range []uintptr{iconBig, iconSmall} {
		icon, _, _ := procSendMessageW.Call(handle, wmGetIcon, iconType, 0)
		if icon == 0 {
			test.Fatalf("WM_GETICON(%d) 没有返回已设置的图标", iconType)
		}
	}
	releaseNew, err := prepared.Apply(handle)
	if err != nil {
		test.Fatal(err)
	}
	release()
	release = nil
	for _, iconType := range []uintptr{iconBig, iconSmall} {
		if icon, _, _ := procSendMessageW.Call(handle, wmGetIcon, iconType, 0); icon == 0 {
			test.Errorf("释放旧图标影响了新的窗口图标 %d", iconType)
		}
	}
	releaseNew()
	for _, iconType := range []uintptr{iconBig, iconSmall} {
		if icon, _, _ := procSendMessageW.Call(handle, wmGetIcon, iconType, 0); icon != 0 {
			test.Fatalf("释放后 WM_GETICON(%d) 仍返回图标 %d", iconType, icon)
		}
	}
}

// TestWindowAppUserModelIDRoundTrip 只创建本测试的隐藏 HWND，不更改进程身份或
// 注册表。验证每个窗口的实际属性，不把属性可读写当作任务栏视觉分组验收。
func TestWindowAppUserModelIDRoundTrip(test *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	ole32 := syscall.NewLazyDLL("ole32.dll")
	result, _, _ := ole32.NewProc("CoInitializeEx").Call(0, 2)
	if int32(result) < 0 {
		test.Fatalf("CoInitializeEx: HRESULT 0x%08X", uint32(result))
	}
	defer ole32.NewProc("CoUninitialize").Call()

	first := createIdentityTestWindow(test)
	defer user32.NewProc("DestroyWindow").Call(first)
	second := createIdentityTestWindow(test)
	defer user32.NewProc("DestroyWindow").Call(second)

	if initial := readIdentityTestWindow(test, second); initial != "" {
		test.Fatalf("new window already has explicit identity: %q", initial)
	}
	firstID, secondID := "nspark.plugin.dev.test.first", "nspark.plugin.dev.test.second"
	if err := SetWindowAppUserModelID(first, firstID); err != nil {
		test.Fatal(err)
	}
	runtime.GC()
	if actual := readIdentityTestWindow(test, first); actual != firstID {
		test.Fatalf("first identity = %q, want %q", actual, firstID)
	}
	if actual := readIdentityTestWindow(test, second); actual != "" {
		test.Fatalf("setting first window changed second identity: %q", actual)
	}
	if err := SetWindowAppUserModelID(second, secondID); err != nil {
		test.Fatal(err)
	}
	if actual := readIdentityTestWindow(test, second); actual != secondID {
		test.Fatalf("second identity = %q, want %q", actual, secondID)
	}
	if actual := readIdentityTestWindow(test, first); actual != firstID {
		test.Fatalf("second window changed first identity: %q", actual)
	}
	if err := SetWindowAppUserModelID(first, secondID); err != nil {
		test.Fatal(err)
	}
	if actual := readIdentityTestWindow(test, first); actual != secondID {
		test.Fatalf("updated identity = %q, want %q", actual, secondID)
	}
}

func createIdentityTestWindow(test *testing.T) uintptr {
	test.Helper()
	class, err := syscall.UTF16FromString("STATIC")
	if err != nil {
		test.Fatal(err)
	}
	handle, _, callErr := user32.NewProc("CreateWindowExW").Call(
		0, uintptr(unsafe.Pointer(&class[0])), 0, 0, 0, 0, 32, 32, 0, 0, 0, 0,
	)
	runtime.KeepAlive(class)
	if handle == 0 {
		test.Fatalf("CreateWindowExW: %v", callErr)
	}
	return handle
}

func readIdentityTestWindow(test *testing.T, handle uintptr) string {
	test.Helper()
	var store unsafe.Pointer
	result, _, _ := procSHGetPropertyStoreForWindow.Call(
		handle,
		uintptr(unsafe.Pointer(&iidIPropertyStore)),
		uintptr(unsafe.Pointer(&store)),
	)
	if int32(result) < 0 || store == nil {
		test.Fatalf("SHGetPropertyStoreForWindow: HRESULT 0x%08X", uint32(result))
	}
	defer comCall(store, vtableRelease)

	var value propVariant
	result = comCall(store, 5, uintptr(unsafe.Pointer(&pkeyAppUserModelID)), uintptr(unsafe.Pointer(&value)))
	defer syscall.NewLazyDLL("ole32.dll").NewProc("PropVariantClear").Call(uintptr(unsafe.Pointer(&value)))
	if int32(result) < 0 {
		test.Fatalf("IPropertyStore.GetValue: HRESULT 0x%08X", uint32(result))
	}
	if value.vt == 0 {
		return ""
	}
	if value.vt != vtLPWStr || value.value == nil {
		test.Fatalf("unexpected identity variant type: %d", value.vt)
	}
	return systemwindows.UTF16PtrToString((*uint16)(value.value))
}

//go:build windows

package windows

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

// Windows 按窗口设置 AppUserModelID 所需的最小 COM 互操作。
//
// 只调用公开的 SHGetPropertyStoreForWindow + IPropertyStore::SetValue，
// 不修改进程级 AUMID，也不影响其他窗口；这是 Electron setAppDetails 在
// Windows 上使用的能力等价实现。
var (
	shell32                         = syscall.NewLazyDLL("shell32.dll")
	procSHGetPropertyStoreForWindow = shell32.NewProc("SHGetPropertyStoreForWindow")
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type propertyKey struct {
	formatID guid
	pid      uint32
}

// propVariant 只需要 VT_LPWSTR 分支；64 位目标上联合体占 8 字节。
type propVariant struct {
	vt        uint16
	reserved1 uint16
	reserved2 uint16
	reserved3 uint16
	value     uintptr
}

const (
	vtLPWStr = 31

	// IPropertyStore 的 vtable 序号：IUnknown 0-2，GetCount 3，GetAt 4，
	// GetValue 5，SetValue 6，Commit 7。
	vtableRelease  = 2
	vtableSetValue = 6
	vtableCommit   = 7
)

var (
	iidIPropertyStore = guid{
		Data1: 0x886D8EEB, Data2: 0x8CF2, Data3: 0x4446,
		Data4: [8]byte{0x8D, 0x02, 0xCD, 0xBA, 0x1D, 0xBD, 0xCF, 0x99},
	}
	// PKEY_AppUserModel_ID = {9F4C2855-9F79-4B39-A8D0-E1D42DE1D5F3}, 5
	pkeyAppUserModelID = propertyKey{
		formatID: guid{
			Data1: 0x9F4C2855, Data2: 0x9F79, Data3: 0x4B39,
			Data4: [8]byte{0xA8, 0xD0, 0xE1, 0xD4, 0x2D, 0xE1, 0xD5, 0xF3},
		},
		pid: 5,
	}
)

// SetWindowAppUserModelID 为指定 HWND 设置独立的 AppUserModelID。
//
// 调用方必须传入已创建窗口的 HWND；成功后 Windows 会按该 ID 分组任务栏按钮。
// 本函数不设置窗口图标，也不修改进程级 AUMID；失败返回底层 HRESULT 描述。
func SetWindowAppUserModelID(hwnd uintptr, appID string) error {
	if hwnd == 0 {
		return errors.New("windows: window handle is empty")
	}
	if appID == "" {
		return errors.New("windows: AppUserModelID is empty")
	}
	wide, err := syscall.UTF16FromString(appID)
	if err != nil {
		return fmt.Errorf("windows: encode AppUserModelID: %w", err)
	}

	var store unsafe.Pointer
	hr, _, _ := procSHGetPropertyStoreForWindow.Call(
		hwnd,
		uintptr(unsafe.Pointer(&iidIPropertyStore)),
		uintptr(unsafe.Pointer(&store)),
	)
	if hr != 0 || store == nil {
		return fmt.Errorf("windows: SHGetPropertyStoreForWindow failed: HRESULT 0x%08X", uint32(hr))
	}
	defer comCall(store, vtableRelease)

	value := propVariant{vt: vtLPWStr, value: uintptr(unsafe.Pointer(&wide[0]))}
	if hr := comCall(store, vtableSetValue,
		uintptr(unsafe.Pointer(&pkeyAppUserModelID)),
		uintptr(unsafe.Pointer(&value)),
	); hr != 0 {
		return fmt.Errorf("windows: IPropertyStore.SetValue failed: HRESULT 0x%08X", uint32(hr))
	}
	if hr := comCall(store, vtableCommit); hr != 0 {
		return fmt.Errorf("windows: IPropertyStore.Commit failed: HRESULT 0x%08X", uint32(hr))
	}
	runtime.KeepAlive(wide)
	return nil
}

// comCall 调用 COM 对象的指定 vtable 槽位，参数以 uintptr 传递。
func comCall(object unsafe.Pointer, index int, args ...uintptr) uintptr {
	vtable := *(*[32]uintptr)(*(*unsafe.Pointer)(object))
	call := append([]uintptr{uintptr(object)}, args...)
	hr, _, _ := syscall.SyscallN(vtable[index], call...)

	return hr
}

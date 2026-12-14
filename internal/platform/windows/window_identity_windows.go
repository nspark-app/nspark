//go:build windows

package windows

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/png"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/image/draw"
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

// propVariant 只使用 VT_LPWSTR，但仍需保留完整 PROPVARIANT 联合体空间：
// 32 位结构共 16 字节，64 位共 24 字节。指针字段让 GC 能追踪 UTF-16 缓冲区。
type propVariant struct {
	vt        uint16
	reserved1 uint16
	reserved2 uint16
	reserved3 uint16
	value     unsafe.Pointer
	_         uintptr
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
	defer runtime.KeepAlive(wide)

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

	value := propVariant{vt: vtLPWStr, value: unsafe.Pointer(&wide[0])}
	if hr := comCall(store, vtableSetValue,
		uintptr(unsafe.Pointer(&pkeyAppUserModelID)),
		uintptr(unsafe.Pointer(&value)),
	); hr != 0 {
		return fmt.Errorf("windows: IPropertyStore.SetValue failed: HRESULT 0x%08X", uint32(hr))
	}
	if hr := comCall(store, vtableCommit); hr != 0 {
		return fmt.Errorf("windows: IPropertyStore.Commit failed: HRESULT 0x%08X", uint32(hr))
	}
	return nil
}

// comCall 调用 COM 对象的指定 vtable 槽位，参数以 uintptr 传递。
func comCall(object unsafe.Pointer, index int, args ...uintptr) uintptr {
	vtable := *(*unsafe.Pointer)(object)
	method := *(*uintptr)(unsafe.Add(vtable, uintptr(index)*unsafe.Sizeof(uintptr(0))))
	call := append([]uintptr{uintptr(object)}, args...)
	hr, _, _ := syscall.SyscallN(method, call...)

	return hr
}

// 设置窗口图标所需的最小 user32 绑定。
var (
	user32                  = syscall.NewLazyDLL("user32.dll")
	procCreateIconFromResEx = user32.NewProc("CreateIconFromResourceEx")
	procSendMessageW        = user32.NewProc("SendMessageW")
)

const (
	wmGetIcon  = 0x007F
	wmSetIcon  = 0x0080
	iconSmall  = 0
	iconBig    = 1
	iconResVer = 0x00030000
	// 输入沿用安装器的 PNG 重编码边界，窗口位图另设尺寸上限。
	maxWindowIconBytes  = 1 << 20
	maxWindowIconPixels = 1 << 20
	maxWindowIconSide   = 2048
	maxIconSide         = 256
)

// WindowIcon 只持有已准备好的位图，可在后台创建，尚未分配 GDI 句柄。
type WindowIcon struct {
	dib []byte
}

// DecodeWindowIcon 在完整解码前检查尺寸，将图标等比缩小并居中到透明方形画布。
func DecodeWindowIcon(pngData []byte) (*WindowIcon, error) {
	if len(pngData) > maxWindowIconBytes {
		return nil, errors.New("windows: icon PNG exceeds size limit")
	}
	config, err := png.DecodeConfig(bytes.NewReader(pngData))
	if err != nil {
		return nil, fmt.Errorf("windows: read icon PNG header: %w", err)
	}
	width, height := config.Width, config.Height
	if width > maxWindowIconSide || height > maxWindowIconSide || width*height > maxWindowIconPixels {
		return nil, fmt.Errorf("windows: icon size %dx%d is unsupported", width, height)
	}
	img, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		return nil, fmt.Errorf("windows: decode icon PNG: %w", err)
	}
	longest := max(width, height)
	side := min(longest, maxIconSide)
	if width != side || height != side {
		width = max(1, (width*side+longest/2)/longest)
		height = max(1, (height*side+longest/2)/longest)
		canvas := image.NewRGBA(image.Rect(0, 0, side, side))
		target := image.Rect(0, 0, width, height).Add(image.Pt((side-width)/2, (side-height)/2))
		draw.CatmullRom.Scale(canvas, target, img, img.Bounds(), draw.Src, nil)
		img = canvas
	}
	return &WindowIcon{dib: iconDIB(img, side, side)}, nil
}

// Apply 给窗口设置大、小图标，调用方在窗口关闭时释放本次创建的句柄。
func (icon *WindowIcon) Apply(hwnd uintptr) (func(), error) {
	if hwnd == 0 || icon == nil || len(icon.dib) == 0 {
		return nil, errors.New("windows: window handle or icon is empty")
	}
	handle, _, _ := procCreateIconFromResEx.Call(
		uintptr(unsafe.Pointer(&icon.dib[0])), uintptr(len(icon.dib)), 1, iconResVer, 0, 0, 0,
	)
	if handle == 0 {
		return nil, errors.New("windows: CreateIconFromResourceEx failed")
	}
	procSendMessageW.Call(hwnd, wmSetIcon, iconBig, handle)
	procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, handle)

	return func() {
		// 窗口清理可能早于 HWND 销毁，只解绑自己仍持有的图标。
		for _, kind := range []uintptr{iconBig, iconSmall} {
			if current, _, _ := procSendMessageW.Call(hwnd, wmGetIcon, kind, 0); current == handle {
				procSendMessageW.Call(hwnd, wmSetIcon, kind, 0)
			}
		}
		procDestroyIcon.Call(handle)
	}, nil
}

// iconDIB 把图像编码为 CreateIconFromResourceEx 接受的 32bpp 图标位图。
//
// 布局为 BITMAPINFOHEADER + 自底向上的 BGRA 像素 + 全零 AND 掩码；alpha 通道
// 由 32bpp 像素本身提供。
func iconDIB(img image.Image, width, height int) []byte {
	maskStride := (width + 31) / 32 * 4
	size := 40 + width*height*4 + maskStride*height
	data := make([]byte, size)

	header := data[:40]
	binary.LittleEndian.PutUint32(header[0:], 40)
	binary.LittleEndian.PutUint32(header[4:], uint32(width))
	binary.LittleEndian.PutUint32(header[8:], uint32(height*2))
	binary.LittleEndian.PutUint16(header[12:], 1)
	binary.LittleEndian.PutUint16(header[14:], 32)
	binary.LittleEndian.PutUint32(header[20:], uint32(width*height*4+maskStride*height))

	offset := 40
	for y := height - 1; y >= 0; y-- {
		for x := 0; x < width; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			data[offset+0] = byte(b >> 8)
			data[offset+1] = byte(g >> 8)
			data[offset+2] = byte(r >> 8)
			data[offset+3] = byte(a >> 8)
			offset += 4
		}
	}

	return data
}

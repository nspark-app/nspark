//go:build windows

package windows

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"runtime"
	"testing"
	"unsafe"
)

func TestPropVariantMatchesWindowsABI(test *testing.T) {
	wantSize := uintptr(24)
	if runtime.GOARCH == "386" {
		wantSize = 16
	}
	if size := unsafe.Sizeof(propVariant{}); size != wantSize {
		test.Fatalf("PROPVARIANT size = %d, want %d", size, wantSize)
	}
	if offset := unsafe.Offsetof(propVariant{}.value); offset != 8 {
		test.Fatalf("PROPVARIANT union offset = %d, want 8", offset)
	}
}

// TestSetWindowAppUserModelIDRejectsInvalidInput 验证空句柄与空 ID 不会调用系统 API。
func TestSetWindowAppUserModelIDRejectsInvalidInput(t *testing.T) {
	if err := SetWindowAppUserModelID(0, "nspark.plugin.dev.example"); err == nil {
		t.Fatal("空 HWND 应返回错误")
	}
	if err := SetWindowAppUserModelID(1, ""); err == nil {
		t.Fatal("空 AppUserModelID 应返回错误")
	}
}

// TestIconDIBLayout 验证 32bpp 图标位图头、尺寸与自底向上的 BGRA 像素。
func TestIconDIBLayout(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	dib := iconDIB(img, 16, 16)

	maskStride := (16 + 31) / 32 * 4
	wantLen := 40 + 16*16*4 + maskStride*16
	if len(dib) != wantLen {
		t.Fatalf("DIB 长度 = %d，期望 %d", len(dib), wantLen)
	}
	if width := binary.LittleEndian.Uint32(dib[4:]); width != 16 {
		t.Fatalf("DIB 宽度 = %d", width)
	}
	if height := binary.LittleEndian.Uint32(dib[8:]); height != 32 {
		t.Fatalf("DIB 高度字段 = %d，期望 XOR+AND 两倍", height)
	}
	// (0,0) 的像素位于最后一行（自底向上）。
	offset := 40 + 15*16*4
	if got := dib[offset : offset+4]; !bytes.Equal(got, []byte{30, 20, 10, 255}) {
		t.Fatalf("BGRA 像素 = %v", got)
	}
}

// TestSetWindowIconFromPNGRejectsInvalidInput 验证空句柄与无效 PNG 不会调用系统 API。
func TestSetWindowIconFromPNGRejectsInvalidInput(t *testing.T) {
	if _, err := SetWindowIconFromPNG(0, []byte("png")); err == nil {
		t.Fatal("空 HWND 应返回错误")
	}
	if _, err := SetWindowIconFromPNG(1, []byte("not a png")); err == nil {
		t.Fatal("无效 PNG 应返回错误")
	}
}

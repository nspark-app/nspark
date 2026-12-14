//go:build windows

package windows

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/draw"
	"image/png"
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

func TestWindowIconRejectsInvalidInput(test *testing.T) {
	if _, err := (&WindowIcon{}).Apply(1); err == nil {
		test.Fatal("空位图应返回错误")
	}
	if _, err := DecodeWindowIcon([]byte("not a png")); err == nil {
		test.Fatal("无效 PNG 应返回错误")
	}
	for _, size := range []image.Point{{2049, 1}, {1, 2049}, {1025, 1024}} {
		if _, err := DecodeWindowIcon(windowIconPNG(test, size)); err == nil {
			test.Errorf("不应接受超限图标 %v", size)
		}
	}
	data := windowIconPNG(test, image.Pt(32, 32))
	if _, err := DecodeWindowIcon(append(data, make([]byte, maxWindowIconBytes)...)); err == nil {
		test.Fatal("不应接受超过字节限额的图标")
	}
}

func windowIconPNG(test *testing.T, size image.Point) []byte {
	test.Helper()
	pixels := image.NewRGBA(image.Rectangle{Max: size})
	draw.Draw(pixels, pixels.Bounds(), image.NewUniform(color.RGBA{R: 40, G: 90, B: 210, A: 255}), image.Point{}, draw.Src)
	var data bytes.Buffer
	if err := png.Encode(&data, pixels); err != nil {
		test.Fatal(err)
	}
	return data.Bytes()
}

// 直接检查 DIB 不透明区域，确保非方形资源居中且没有拉伸或裁切。
func TestDecodeWindowIconFitsCanvas(test *testing.T) {
	for _, scenario := range []struct {
		size image.Point
		side int
		want image.Rectangle
	}{
		{image.Pt(32, 32), 32, image.Rect(0, 0, 32, 32)},
		{image.Pt(1024, 1024), 256, image.Rect(0, 0, 256, 256)},
		{image.Pt(512, 256), 256, image.Rect(0, 64, 256, 192)},
		{image.Pt(24, 48), 48, image.Rect(12, 0, 36, 48)},
		{image.Pt(1, 2048), 256, image.Rect(127, 0, 128, 256)},
	} {
		icon, err := DecodeWindowIcon(windowIconPNG(test, scenario.size))
		if err != nil {
			test.Fatal(err)
		}
		if _, err := icon.Apply(0); err == nil {
			test.Fatal("空 HWND 应返回错误")
		}
		side := int(binary.LittleEndian.Uint32(icon.dib[4:]))
		if side != scenario.side || int(binary.LittleEndian.Uint32(icon.dib[8:])) != side*2 {
			test.Fatalf("输入 %v 生成的 DIB 画布尺寸异常", scenario.size)
		}
		for row := range side {
			for column := range side {
				offset := 40 + 4*((side-1-row)*side+column)
				alpha := icon.dib[offset+3]
				inside := image.Pt(column, row).In(scenario.want)
				if (inside && alpha < 254) || (!inside && alpha != 0) {
					test.Fatalf("输入 %v 在 (%d,%d) 的 alpha 为 %d，预期内容区域 %v", scenario.size, column, row, alpha, scenario.want)
				}
			}
		}
	}
}

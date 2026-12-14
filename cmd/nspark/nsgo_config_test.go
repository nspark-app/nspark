package main

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/project"

	"github.com/nspark-dev/nspark/internal/app"
	"github.com/nspark-dev/nspark/internal/plugin/install"
)

func loadNSGoConfig(test *testing.T) *project.Config {
	test.Helper()
	_, sourceFile, _, ok := runtime.Caller(0)
	if !ok {
		test.Fatal("runtime.Caller() failed")
	}
	config, err := project.Load(filepath.Dir(sourceFile))
	if err != nil {
		test.Fatalf("project.Load() error = %v", err)
	}
	return config
}

// TestWindowsBrandIcon 验证实际打包输入，防止误用带白底或留白的展示图。
func TestWindowsBrandIcon(test *testing.T) {
	config := loadNSGoConfig(test)
	file, err := os.Open(config.Icon.Windows)
	if err != nil {
		test.Fatal(err)
	}
	defer file.Close()
	icon, err := png.Decode(file)
	if err != nil {
		test.Fatal(err)
	}
	if bounds := icon.Bounds(); bounds != image.Rect(0, 0, 512, 512) {
		test.Fatalf("Windows 品牌图标尺寸异常 %v", bounds)
	}
	for _, corner := range []image.Point{{0, 0}, {511, 0}, {0, 511}, {511, 511}} {
		if _, _, _, alpha := icon.At(corner.X, corner.Y).RGBA(); alpha != 0 {
			test.Errorf("图标圆角 %v 不透明，alpha = %d", corner, alpha)
		}
	}
	blue := color.NRGBA{R: 0x2b, G: 0x4a, B: 0xc7, A: 0xff}
	for _, edge := range []image.Point{{0, 256}, {511, 256}, {256, 0}, {256, 511}} {
		if got := color.NRGBAModel.Convert(icon.At(edge.X, edge.Y)); got != blue {
			test.Errorf("图标底板边缘 %v 颜色 = %v，期望 %v", edge, got, blue)
		}
	}
}

// TestNSGoConfigAssociatesNSParkPackage 固定 Windows 安装程序的文件关联声明。
// 声明缺失时安装后不会注册 .nspp，双击包文件的入口会静默失效；
// 这里同时要求扩展名与运行时的安装包后缀一致，避免两处定义漂移。
func TestNSGoConfigAssociatesNSParkPackage(t *testing.T) {
	config := loadNSGoConfig(t)
	if config.Version != app.Version {
		t.Fatalf("nsgo.yaml version %q 与 app.Version %q 不一致", config.Version, app.Version)
	}

	extension := strings.TrimPrefix(install.Extension, ".")
	for _, fileType := range config.FileTypes {
		for _, declared := range fileType.Extensions {
			if strings.EqualFold(declared, extension) {
				return
			}
		}
	}
	t.Fatalf("nsgo.yaml 未声明 %s 文件关联", install.Extension)
}

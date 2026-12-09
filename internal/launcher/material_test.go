package launcher_test

import (
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
)

// TestWindowSurfaceBackground 区分应用叠层、系统材质、无效果及高对比度回退。
// 合成环境只验证应用绘制色，不据此推断 HWND 的原生主题。
func TestWindowSurfaceBackground(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("本测试使用合成的系统主题/材质报告")
	}
	for _, tc := range []struct {
		name       string
		os         core.OS
		appearance core.Appearance
		material   desktop.WindowMaterial
		contrast   bool
		background core.Color
		want       core.Color
	}{
		{name: "系统云母透明", os: core.OSWindows, material: desktop.WindowMaterialMica,
			background: core.RGB(0xFCFCFC), want: core.Transparent},
		{name: "强制深色云母叠层", os: core.OSWindows, appearance: core.AppearanceDark,
			material: desktop.WindowMaterialMica, background: core.RGB(0x202020), want: core.RGB(0x202020).Faded(0.72)},
		{name: "强制浅色亚克力叠层", os: core.OSWindows, appearance: core.AppearanceLight,
			material: desktop.WindowMaterialAcrylic, background: core.RGB(0xFCFCFC), want: core.RGB(0xFCFCFC).Faded(0.72)},
		{name: "无实际材质实色", os: core.OSWindows, appearance: core.AppearanceDark,
			background: core.RGB(0x202020), want: core.RGB(0x202020)},
		{name: "高对比度实色", os: core.OSWindows, appearance: core.AppearanceDark,
			material: desktop.WindowMaterialMica, contrast: true, background: core.RGB(0x202020), want: core.RGB(0x202020)},
		{name: "其它平台不套兼容层", os: core.OSMacOS, appearance: core.AppearanceDark,
			material: desktop.WindowMaterialMica, background: core.RGB(0x202020), want: core.Transparent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
				cx.SetAppearance(tc.appearance)
				return core.View{TestID: "surface", Style: core.Style{Width: core.Pt(100), Height: core.Pt(100)}, StyleFunc: func() core.Style {
					return core.Style{Background: launcher.WindowSurfaceBackground(cx, tc.background)}
				}}
			}, nsgotest.Environment(core.Environment{
				OS: tc.os, Idiom: core.IdiomDesktop, WindowMaterial: tc.material, IncreaseContrast: tc.contrast,
			}))
			if got := app.Find("id:surface").Style.Background; got != tc.want {
				t.Fatalf("应用背景 = %#x，期望 %#x", got, tc.want)
			}
		})
	}
}

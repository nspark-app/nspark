package preview

import (
	"fmt"
	"runtime"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// themeChoice 是预览主题下拉的一项。
type themeChoice struct {
	value      string
	title      string
	appearance core.Appearance
}

var themeChoices = [...]themeChoice{
	{value: "system", title: "跟随系统", appearance: core.AppearanceSystem},
	{value: "light", title: "浅色", appearance: core.AppearanceLight},
	{value: "dark", title: "深色", appearance: core.AppearanceDark},
}

// materialChoice 是预览窗口材质下拉的一项。
type materialChoice struct {
	value    string
	title    string
	material desktop.WindowMaterial
}

var materialChoices = [...]materialChoice{
	{value: "none", title: "无（实色）", material: desktop.WindowMaterialNone},
	{value: "mica", title: "云母", material: desktop.WindowMaterialMica},
	{value: "acrylic", title: "亚克力", material: desktop.WindowMaterialAcrylic},
	{value: "tabbed", title: "云母（Mica Alt）", material: desktop.WindowMaterialTabbed},
}

// resolveTheme 把 CLI/预览信号中的值转换为 NSGo 外观；空值跟随系统。
func resolveTheme(value string) (themeChoice, error) {
	if value == "" {
		value = "system"
	}
	for _, choice := range themeChoices {
		if choice.value == value {
			return choice, nil
		}
	}

	return themeChoice{}, fmt.Errorf("preview: invalid theme %q", value)
}

// resolveMaterial 把 CLI/预览信号中的值转换为 NSGo 窗口材质。
// 空值在 Windows 上使用云母，其他平台保持无材质。
func resolveMaterial(value string) (materialChoice, error) {
	if value == "" {
		if runtime.GOOS == "windows" {
			value = "mica"
		} else {
			value = "none"
		}
	}
	for _, choice := range materialChoices {
		if choice.value == value {
			return choice, nil
		}
	}

	return materialChoice{}, fmt.Errorf("preview: invalid material %q", value)
}

// themeTitle 返回主题的显示名称；异常值退回跟随系统。
func themeTitle(value string) string {
	for _, choice := range themeChoices {
		if choice.value == value {
			return choice.title
		}
	}

	return themeChoices[0].title
}

// materialTitle 返回材质的显示名称；异常值退回无材质。
func materialTitle(value string) string {
	for _, choice := range materialChoices {
		if choice.value == value {
			return choice.title
		}
	}

	return materialChoices[0].title
}

// bootstrapMaterial 让 Windows 窗口从带材质的合成通道开始，之后才能
// 在运行期切换材质；最终显示的仍是调用方选择的材质。
func bootstrapMaterial(material desktop.WindowMaterial) desktop.WindowMaterial {
	if runtime.GOOS == "windows" && material == desktop.WindowMaterialNone {
		return desktop.WindowMaterialMica
	}

	return material
}

// Package tsxicons 注册插件 TSX 可引用的宿主图标。
//
// tsx/ui 的图标表不属于 nsgo/ui 的组件注册，插件运行时和开发预览必须
// 显式注册名称。宿主内置 github.com/ayangweb/nsgo-iconify/icons/lucide
// 的完整图标集，插件在 icon 属性中直接使用 Iconify 的 kebab-case 名称。
package tsxicons

import (
	tsxui "github.com/nsgo-dev/nsgo/tsx/ui"
)

//go:generate go run gen_lucide.go

func init() {
	tsxui.Icons(lucideIcons)
}

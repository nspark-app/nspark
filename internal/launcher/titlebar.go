package launcher

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

// DetachedHeaderHeight 是独立窗口标题栏的紧凑设计高度。
const DetachedHeaderHeight core.Points = 38

// DetachedHeaderOptions 只承载已实现的标题和工具，不绘制虚假的插件输入/开发者按钮。
type DetachedHeaderOptions struct {
	TestID, TitleTestID string
	Title               string
	// Icon 使用宿主已持有的图标；nil 时使用通用插件图标，不读取包内文件。
	Icon *core.SVG
	// IconURI 只提供宿主重编码后的内存 PNG，加载失败时仍显示 Icon。
	IconURI func() string
	// Extra 位于标题与右侧工具之间（例如设置搜索框）；nil 时不占位。
	Extra   core.Node
	Actions []core.Node
	Pinned  *core.Signal[bool]
}

// DetachedHeaderForContent 从宿主正文描述构造独立窗口标题栏；设置与插件可复用同一装配路径。
// 页面正文、生命周期和能力仍由各自宿主模块持有。
func DetachedHeaderForContent(cx *core.Scope, content *Content) core.Node {
	if content == nil {
		return nil
	}
	actions := content.DetachedActions
	if actions == nil {
		actions = content.Actions
	}
	testID, titleTestID := content.DetachedTestID, content.DetachedTitleTestID
	if testID == "" {
		testID, titleTestID = "plugin-detached-header", "plugin-detached-title"
	}
	return DetachedHeader(cx, DetachedHeaderOptions{
		TestID: testID, TitleTestID: titleTestID,
		Title: content.Title, Icon: content.Icon, IconURI: content.IconURI, Extra: content.Center,
		Actions: []core.Node{actions}, Pinned: content.Pinned,
	})
}

// DetachedHeader 统一插件和内置设置的独立标题栏：左侧图标与单行标题、右侧工具，
// 最右保留 NSGo 系统三按钮。尺寸/材质只更新样式，不影响正文生命周期。
func DetachedHeader(cx *core.Scope, options DetachedHeaderOptions) core.Node {
	icon := options.Icon
	if icon == nil {
		icon = entryIcons()["apps"]
	}
	fallback := core.SVGView{TestID: options.TestID + "-icon", SVG: icon, Style: core.Style{
		Width: core.Pt(28), Height: core.Pt(28), FlexShrink: core.NoShrink,
	}}
	var image core.Node = fallback
	if options.IconURI != nil {
		image = core.Dynamic(func(*core.Scope) core.Node {
			return entryImage(options.IconURI(), fallback)
		})
	}
	children := []core.Node{
		image,
		core.Text{TestID: options.TitleTestID, Content: options.Title, Label: options.Title,
			MaxLines: 1, Style: core.Style{
				MaxWidth: core.Pt(120), FontSize: 13, FontWeight: core.FontWeightMedium,
				FlexShrink: core.Shrink(1),
			}},
	}
	if options.Pinned != nil {
		options.Actions = append(options.Actions, pinButton(cx, options.TestID+"-pin", options.Pinned))
	}
	children = append(children,
		core.View{Style: core.Style{Direction: core.Row, FlexGrow: 1, FlexShrink: core.Shrink(1)},
			Children: []core.Node{options.Extra}},
		core.View{TestID: options.TestID + "-tools",
			Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOff},
			Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, ColumnGap: 4,
				FlexShrink: core.NoShrink},
			Children: options.Actions},
	)
	return core.View{
		TestID: options.TestID, Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOn},
		StyleFunc: func() core.Style {
			bar := desktop.TitleBar(cx)
			text, border := core.RGB(0x222222), core.RGBA(0x000000, 0.10)
			if cx.Env().Dark() {
				text, border = core.RGB(0xF2F2F2), core.RGBA(0xFFFFFF, 0.10)
			}
			return core.Style{
				Height: core.Pt(max(DetachedHeaderHeight, bar.Top)), FlexShrink: core.NoShrink,
				Direction: core.Row, AlignItems: core.AlignCenter, ColumnGap: 8,
				Padding: core.Edges{Left: 12 + bar.Left, Right: 8 + bar.Right},
				Borders: core.Edges{Bottom: 1}, BorderColor: border, Color: text,
				Background: DetachedHeaderBackground(cx),
			}
		},
		Children: children,
	}
}

// DetachedHeaderBackground 只在 NSGo 实际显示底材时叠色；无材质/高对比度用实色。
// 跟随系统时云母透明、亚克力叠色；强制主题的整窗叠层由父容器绘制，头栏不重复。
func DetachedHeaderBackground(cx *core.Scope) core.Color {
	dark := cx.Env().Dark()
	background := core.RGB(0xFCFCFC)
	if dark {
		background = core.RGB(0x202020)
	}
	if !desktop.ShowsMaterial(cx) || cx.Env().IncreaseContrast() {
		return background
	}
	if forcedWindowsAppearance(cx) {
		return core.Transparent
	}
	if cx.Env().WindowMaterial() == desktop.WindowMaterialAcrylic {
		return background.Faded(0.72)
	}
	return core.Transparent
}

// TitlebarToolStyle 使用透明底色及局部悬停叠色，文字/图标不随透明度衰减。
func TitlebarToolStyle(cx *core.Scope) core.Style {
	color, hover := core.RGB(0x666666), core.RGBA(0x000000, 0.05)
	if cx.Env().Dark() {
		color, hover = core.RGB(0xBFC0C3), core.RGBA(0xFFFFFF, 0.08)
	}
	return core.Style{
		Width: core.Pt(28), Height: core.Pt(28), FlexShrink: core.NoShrink,
		Direction: core.Row, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
		CornerRadius: 4, Color: color, Hover: &core.Style{Background: hover},
		FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: color},
	}
}

func pinButton(cx *core.Scope, testID string, pinned *core.Signal[bool]) core.Node {
	return base.Button{
		TestID: testID,
		LabelFunc: func() string {
			if pinned.Get() {
				return "取消置顶"
			}
			return "置顶窗口"
		},
		Selected: pinned.Get,
		Desktop:  core.DesktopViewProps{WindowDrag: core.WindowDragOff},
		StyleFunc: func() core.Style {
			style := TitlebarToolStyle(cx)
			if pinned.Get() {
				style.Color = core.RGB(0x006BE0)
				if cx.Env().Dark() {
					style.Color = core.RGB(0x76B9FF)
				}
				style.Background = style.Color.Faded(0.12)
			}
			return style
		},
		OnPress: func(core.PressEvent) {
			value := !pinned.GetUntracked()
			pinned.Set(value)
			level := core.WindowLevelNormal
			if value {
				level = core.WindowLevelFloating
			}
			cx.SetWindowLevel(level)
		},
		Children: []core.Node{core.Icon{SVG: titlebarPinIcon, Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}},
	}
}

// TitlebarMoreIcon 使用通用几何图形，不复制参考产品的专有品牌素材。
var TitlebarMoreIcon = core.MustParseSVG([]byte(`<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg"><circle cx="5" cy="12" r="1.6"/><circle cx="12" cy="12" r="1.6"/><circle cx="19" cy="12" r="1.6"/></svg>`))

var titlebarPinIcon = core.MustParseSVG([]byte(`<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3h8M9 3v7l-3 4v2h12v-2l-3-4V3M12 16v6"/></svg>`))

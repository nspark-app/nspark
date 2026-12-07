package app

import (
	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// panelContent 把设置正文接入一直存活的启动器卡片，不另建设置窗口。
// Holder 只在同一 tree 内保留正文；不将 NSGo 0.5.0 的 Holder 冒充跨窗迁移 API。
func (a *Application) panelContent(
	index func() *search.Index,
	brand *core.SVG,
	mode *core.Signal[string],
	settings settingsview.Options,
	showSettings, showLauncher func(),
) func(*core.Scope) core.Node {
	return func(view *core.Scope) core.Node {
		settings.Size = func() core.Size {
			size := core.Size{Width: launcher.PanelWidth, Height: settingsview.Height}
			area := view.Env().Display().VisibleFrame.Size
			if area.Width > 0 {
				size.Width = min(size.Width, max(110, area.Width-2*launcher.PanelShadowInset))
			}
			if area.Height > 0 {
				size.Height = min(size.Height, max(1, area.Height-2*launcher.PanelShadowInset-launcher.HeaderHeight))
			}
			return size
		}
		var holder *core.Holder
		settingsBack := &settingsview.BackHandler{}
		settings.Back = settingsBack
		end := func() {
			// 真正结束会销毁正文 Scope，触发安装取消与 picker owner 失效。
			// 该动作不是退出应用；后台提交仍按实际 CommitResult 报告。
			if holder != nil {
				holder.Dispose()
				holder = nil
			}
			showLauncher()
		}
		content := func() *launcher.Content {
			if mode.Get() != panelModeSettings {
				return nil
			}
			if holder == nil {
				holder = core.NewHolder(view, settingsview.Content(view, settings))
			}
			return &launcher.Content{
				Title: "设置", Body: holder.Place(), BackPress: settingsBack.Handle,
				Back: showLauncher, End: end,
				Actions: settingsPanelActions(brand, settings, showLauncher, end),
			}
		}
		return a.launcherContent(index, brand, showSettings, content)(view)
	}
}

// settingsPanelActions 让右侧品牌与其左边的三点按钮操作同一个当前内容菜单。
// 当前没有插件运行时或跨窗搬移接口，菜单只列真实接线的分组、返回和结束。
func settingsPanelActions(brand *core.SVG, settings settingsview.Options, back, end func()) core.Node {
	return core.Dynamic(func(cx *core.Scope) core.Node {
		dark := cx.Env().Dark()
		text, background, border, hover := core.RGB(0x2D2A2A), core.RGB(0xF9F1F0), core.RGB(0xD8CAC7), core.RGB(0xF1E9E8)
		if dark {
			text, background, border, hover = core.RGB(0xF3EDEC), core.RGB(0x262120), core.RGB(0x4A403E), core.RGB(0x37302F)
		}
		itemStyle := core.Style{
			Height: core.Pt(32), Direction: core.Row, AlignItems: core.AlignCenter,
			Padding: core.Symmetric(0, 12), CornerRadius: 4, FontSize: 13, Color: text,
			Hover: &core.Style{Background: hover}, Focus: &core.Style{Background: hover},
		}
		chooseSection := func(value string) {
			if settings.Section != nil {
				settings.Section.Set(value)
			}
		}
		return base.Menu{
			TestID: "panel-content-actions", Label: "设置操作", Align: core.AlignEnd, Offset: 4,
			Style: core.Style{Height: core.Pt(34), Direction: core.Row, AlignItems: core.AlignCenter,
				CornerRadius: 4, FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: text}},
			PopupStyle: core.Style{Width: core.Pt(208), Background: background, BorderWidth: 1,
				BorderColor: border, CornerRadius: 6, Padding: core.All(4)},
			Trigger: core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, ColumnGap: 8},
				Children: []core.Node{
					core.Text{TestID: "panel-content-more", Content: "⋮",
						Style: core.Style{Color: text, FontSize: 22}},
					core.SVGView{TestID: "panel-content-icon", SVG: brand,
						Style: core.Style{Width: core.Pt(34), Height: core.Pt(34)}},
				},
			},
			Children: []core.Node{
				base.MenuItem{TestID: "panel-action-appearance", Style: itemStyle,
					OnSelect: func() { chooseSection(settingsview.SectionAppearance) },
					Children: []core.Node{core.Text{Content: "外观设置"}}},
				base.MenuItem{TestID: "panel-action-plugins", Style: itemStyle,
					OnSelect: func() {
						chooseSection(settingsview.SectionPlugins)
						if settings.Plugins.Refresh != nil && settings.Plugins.State != nil {
							state := settings.Plugins.State()
							if !state.Busy() && state.Preview == nil && !state.RecoveryRequired {
								settings.Plugins.Refresh()
							}
						}
					},
					Children: []core.Node{core.Text{Content: "插件管理"}}},
				base.MenuSeparator{Style: core.Style{Height: core.Pt(1), Background: border, Margin: core.Symmetric(4, 0)}},
				base.MenuItem{TestID: "panel-action-back", Style: itemStyle, OnSelect: back,
					Children: []core.Node{core.Text{Content: "返回搜索"}}},
				base.MenuItem{TestID: "panel-action-end", Style: itemStyle, OnSelect: end,
					Children: []core.Node{core.Text{Content: "结束运行"},
						core.Text{Content: "Ctrl+Q", Style: core.Style{Margin: core.Edges{Left: 16}, FontSize: 11}}}},
			},
		}
	})
}

// showPanelMode 在同一主面板内切换正文；已显示时不重复 Focus。
// NSGo 的原生 panel Focus 会重新定位，不能用它表示一次原地内容切换。
func showPanelMode(panel *desktop.Window, mode *core.Signal[string], value string) {
	mode.Set(value)
	if panel != nil && !panel.Visible() {
		panel.Focus()
	}
}

// openLauncherPanel 使用原生面板承载启动器及嵌入正文，尺寸由内容决定。
// 设置正文可以比搜索结果更高，但视觉宽度与四周透明阴影留白始终共用。
func openLauncherPanel(cx *core.Scope, content func(*core.Scope) core.Node) *desktop.Window {
	return desktop.OpenPanel(cx, desktop.PanelOptions{
		Width: launcher.PanelOuterWidth,
		Height: max(launcher.PanelOuterMaxHeight,
			settingsview.Height+launcher.HeaderHeight+2*launcher.PanelShadowInset),
		FitContent: true, Transparent: true, HideOnBlur: true,
		PointerEvents: desktop.WindowPointerPainted,
	}, func(view *core.Scope) core.Node {
		keepLauncherPanelInWorkArea(view)
		return content(view)
	})
}

// keepLauncherPanelInWorkArea 仅在随正文增高后超出工作区时移动原点。
// 宽高始终交给 FitContent；空间足够时不重新居中、不改变已有位置。
func keepLauncherPanelInWorkArea(view *core.Scope) {
	view.Effect(func() {
		if !desktop.CurrentWindow(view).Visible() || !desktop.CanPlaceWindows(view) {
			return
		}
		frame := desktop.Frame(view)
		area := view.Env().Display().VisibleFrame
		if !frame.Move || frame.Width <= 0 || frame.Height <= 0 || area.Size.Width <= 0 || area.Size.Height <= 0 {
			return
		}
		placed := frame.Within(area)
		if placed.X != frame.X || placed.Y != frame.Y {
			desktop.SetWindowFrame(view, desktop.WindowFrame{X: placed.X, Y: placed.Y, Move: true})
		}
	})
}

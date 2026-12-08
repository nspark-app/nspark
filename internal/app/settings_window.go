package app

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/launcher"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// settingsSession 管理一次内置设置实例及跨窗重挂，不转移安装器的应用级所有权。
// 所有状态只在图线程访问；转移期间销毁旧正文不触发取消。
type settingsSession struct {
	options      settingsview.Options
	transferring bool
	ended        bool
	finish       func()
	window       *desktop.Window
}

func newSettingsSession(cx *core.Scope, options settingsview.Options, finish func()) *settingsSession {
	s := &settingsSession{options: options, finish: finish}
	if s.options.Section == nil {
		s.options.Section = core.NewSignal(cx, settingsview.SectionAppearance)
	}
	s.options.Page = settingsview.NewPageState(cx)
	s.options.Back = &settingsview.BackHandler{}
	s.options.OnDispose = s.dispose
	return s
}

// dispose 幂等结束当前实例，跨窗重挂由新正文继续拥有取消责任。
func (s *settingsSession) dispose() {
	if s.transferring || s.ended {
		return
	}
	s.ended = true
	s.options.Back.Clear()
	if s.finish != nil {
		s.finish()
	}
}

// openDetachedSettings 重建同一内置设置页面，保留详情选择、分组与后台预览。
// Holder、菜单、风险确认、焦点和滚动位置不跨 Tree 复用；不创建第三方运行会话。
func openDetachedSettings(owner *core.Scope, brand *core.SVG, session *settingsSession) {
	options := session.options
	// 内置设置只有一个实例；主入口传来的分组请求仍作用于该独立窗口。
	var window *desktop.Window
	// 回调在选择器答复时执行，窗口此时已创建；不唤起主面板的其它设置实例。
	options.Activate = func() {
		if session.ended || window == nil || window.Closed() {
			return
		}
		options.Section.Set(settingsview.SectionPlugins)
		window.Focus()
	}
	session.options = options
	end := func() {
		if window != nil {
			window.Close()
		}
	}
	window = desktop.OpenWindow(owner, desktop.WindowOptions{
		Title: settingsview.Title,
		Width: settingsview.Width, Height: settingsview.Height + launcher.HeaderHeight,
		TitleBar: desktop.TitleBarHidden, TitleBarHeight: launcher.HeaderHeight,
		Constraints: desktop.WindowConstraints{MinWidth: 600, MinHeight: 360},
	}, func(view *core.Scope) core.Node {
		// 分离后的正文可见性由自身窗口报告，不再跟随主面板的搜索模式。
		options.Visible = desktop.CurrentWindow(view).Visible
		view.Cleanup(session.dispose)
		view.OnKeyWith("ctrl+q", core.KeyOptions{When: core.KeyAlways}, end)
		view.OnBackPress(options.Back.Handle)
		options.Size = func() core.Size {
			size := view.Env().Window()
			return core.Size{
				Width:  size.Width,
				Height: max(1, size.Height-max(launcher.HeaderHeight, desktop.TitleBar(view).Top)),
			}
		}
		return core.View{
			TestID: "settings-detached", Style: core.Style{Direction: core.Column, FlexGrow: 1},
			Children: []core.Node{
				core.Dynamic(func(cx *core.Scope) core.Node {
					color, border := core.RGB(0x2D2A2A), core.RGB(0xD8CAC7)
					background := core.RGB(0xF9F1F0)
					if cx.Env().Dark() {
						color, border, background = core.RGB(0xF3EDEC), core.RGB(0x4A403E), core.RGB(0x262120)
					}
					controls := desktop.TitleBar(view)
					return core.View{
						TestID:  "settings-detached-header",
						Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOn},
						Style: core.Style{
							Height: core.Pt(max(launcher.HeaderHeight, controls.Top)), FlexShrink: core.NoShrink,
							Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10,
							Padding:    core.Edges{Left: 12 + controls.Left, Right: 8 + controls.Right},
							Background: background, Borders: core.Edges{Bottom: 1}, BorderColor: border,
						},
						Children: []core.Node{
							core.SVGView{SVG: brand, Style: core.Style{Width: core.Pt(24), Height: core.Pt(24)}},
							core.Text{Content: "设置", Style: core.Style{Color: color, FontSize: 14}},
							core.View{Style: core.Style{FlexGrow: 1}},
							settingsPanelActions(brand, options, nil, end, nil),
						},
					}
				}),
				// 正文内部已响应主题、分组与快照；初始化不能订阅 KV 后重跑并误结束实例。
				core.Func(settingsview.Content(owner, options)),
			},
		}
	})
	session.window = window
	window.Focus()
}

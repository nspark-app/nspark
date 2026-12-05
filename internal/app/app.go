// Package app 编排 NSpark 桌面宿主及其 NSGo 资源。
package app

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
)

const (
	appName       = "NSpark"
	hotkey        = "alt+space"
	appSettingsID = "nspark:settings"
)

//go:embed brand.svg
var brandSVG []byte

// Application 将搜索数据、启动操作和桌面资源纳入同一个应用作用域。
type Application struct {
	// settings 是无需扫描即可搜索的静态设置入口。
	settings []search.Entry
	// loadApplications 扫描开始菜单应用入口；允许返回部分结果和错误。
	loadApplications func(context.Context) ([]search.Entry, error)
	// loadIcons 在应用名称可搜索后返回补充图标的独立快照。
	loadIcons func(context.Context, []search.Entry) []search.Entry
	open      func(search.Entry) error
	log       *slog.Logger
}

// New 注入静态设置、开始菜单扫描、可选的图标加载、启动操作和日志记录器。
func New(settings []search.Entry, loadApplications func(context.Context) ([]search.Entry, error),
	loadIcons func(context.Context, []search.Entry) []search.Entry, open func(search.Entry) error, log *slog.Logger,
) *Application {
	return &Application{
		// 宿主保留自己的稳定入口，且不共享调用方的可变切片。
		settings: mergeEntries([]search.Entry{{
			ID: appSettingsID, Title: settingsWindowTitle, Kind: search.HostSetting,
			Keywords: []string{"应用设置", "通用设置", "主题", "外观", "preferences"},
		}}, settings),
		loadApplications: loadApplications,
		loadIcons:        loadIcons,
		open:             open,
		log:              log,
	}
}

// Run 在主线程进入 NSGo 事件循环。退出时 NSGo 释放窗口、托盘及快捷键。
func (a *Application) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// 目前不接收命令行文件，避免在安装流程接入前误处理 .nspark 路径。
	// 单实例标识由 cmd/nspark/nsgo.yaml 交给 NSGo 构建命令注入。
	nsgo.Run(func(cx *core.Scope) { a.start(ctx, cx) }, nsgo.LaunchFiles(nil))
	return ctx.Err()
}

func (a *Application) start(ctx context.Context, cx *core.Scope) {
	desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
	stop := context.AfterFunc(ctx, func() { cx.Post(cx.Quit) })
	cx.Cleanup(func() { stop() })
	applySavedAppearance(cx)

	// 先发布设置入口，让面板和托盘立即可用；开始菜单随后在后台补齐。
	index := core.NewSignal(cx, search.NewIndex(a.settings))

	// 同一个品牌资源用于面板右上角与托盘，不依赖 exe 内的图标资源。
	brand := core.MustParseSVG(brandSVG)
	panel := openLauncherPanel(cx, a.launcherContent(cx, index.Get, brand))
	// 关闭面板视为隐藏，保留托盘、快捷键和可复用的面板。
	panel.OnClosing(cx, func(e *desktop.WindowClosing) {
		e.Cancel()
		panel.Hide()
	})

	key := desktop.RegisterHotKey(cx, hotkey, panel.Toggle)
	desktop.NewTray(cx, desktop.TrayOptions{
		Title: appName, Tooltip: appName, OnClick: panel.Focus,
		View: func(*core.Scope) core.Node {
			return core.SVGView{SVG: brand, Class: "w-full h-full"}
		},
		Menu: func() []desktop.MenuItem {
			items := []desktop.MenuItem{
				{Label: "打开 NSpark", OnSelect: panel.Focus},
				{Label: settingsWindowTitle, OnSelect: func() { openAppSettings(cx).Focus() }},
			}
			switch key.State() {
			case desktop.HotKeyTaken:
				items = append(items, desktop.MenuItem{Label: "Alt+Space 已被占用", Disabled: true})
			case desktop.HotKeyUnsupported:
				items = append(items, desktop.MenuItem{Label: "无法注册 Alt+Space", Disabled: true})
			}
			return append(items, desktop.MenuItem{Separator: true}, desktop.MenuItem{Label: "退出 NSpark", OnSelect: cx.Quit})
		},
	})
	desktop.OnReopen(cx, panel.Focus)
	// 面板与托盘就绪后再加载开始菜单，避免阻塞首次显示。
	a.loadApplicationsAsync(ctx, cx, index)
	panel.Focus()
}

// launcherContent 构建启动器内容，并把宿主的真实窗口可见状态交给视图。
// 平台自动失焦隐藏不会经过打开回调，视图需要据此清空输入并保留最近使用。
func (a *Application) launcherContent(cx *core.Scope, index func() *search.Index, brand *core.SVG) func(*core.Scope) core.Node {
	return func(view *core.Scope) core.Node {
		window := desktop.CurrentWindow(view)
		return launcher.View(view, launcher.Options{
			Index:         index,
			Brand:         brand,
			Hide:          window.Hide,
			WindowVisible: window.Visible,
			Open: func(entry search.Entry) error {
				if entry.Kind == search.HostSetting {
					if entry.ID != appSettingsID {
						return errors.New("app: unknown host setting")
					}
					// 设置窗随应用而非启动器内容存活，也不经过 Windows Shell。
					settings := openAppSettings(cx)
					if settings == nil {
						return errors.New("app: settings window is unavailable")
					}
					window.Hide()
					settings.Focus()
					return nil
				}
				if a.open == nil {
					return errors.New("app: platform entry opener is unavailable")
				}
				if err := a.open(entry); err != nil {
					return err
				}
				window.Hide()
				return nil
			},
		})
	}
}

// openLauncherPanel 使用原生面板承载启动器，并由 NSGo 按内容调整尺寸。
// 尺寸上限包含透明窗口的阴影留白，视觉内容仍由 launcher 控制在设计尺寸内。
func openLauncherPanel(cx *core.Scope, content func(*core.Scope) core.Node) *desktop.Window {
	return desktop.OpenPanel(cx, desktop.PanelOptions{
		Width: launcher.PanelOuterWidth, Height: launcher.PanelOuterMaxHeight,
		FitContent: true, Transparent: true, HideOnBlur: true,
		// 透明留白和阴影不挡住面板背后的点击。
		PointerEvents: desktop.WindowPointerPainted,
	}, func(view *core.Scope) core.Node {
		keepLauncherPanelInWorkArea(view)
		return content(view)
	})
}

// keepLauncherPanelInWorkArea 在面板随内容增高越过屏幕工作区时上移窗口，
// 保持 NSGo 的内容尺寸和默认唤起位置不变。
func keepLauncherPanelInWorkArea(view *core.Scope) {
	view.Effect(func() {
		if !desktop.CurrentWindow(view).Visible() || !desktop.CanPlaceWindows(view) {
			return
		}

		frame := desktop.Frame(view)
		area := view.Env().Display().VisibleFrame
		// 需要平台报告有效位置、尺寸和显示器工作区才能判断越界。
		if !frame.Move || frame.Width <= 0 || frame.Height <= 0 ||
			area.Size.Width <= 0 || area.Size.Height <= 0 {
			return
		}

		placed := frame.Within(area)
		// 已在工作区内时保持原位，避免与默认唤起位置互相干扰。
		if placed.X == frame.X && placed.Y == frame.Y {
			return
		}
		// 只移动原点；尺寸留给 FitContent，避免覆盖 NSGo 刚按内容设置的宽高。
		desktop.SetWindowFrame(view, desktop.WindowFrame{X: placed.X, Y: placed.Y, Move: true})
	})
}

// loadApplicationsAsync 先发布可搜索的应用名称，再补图标；慢图标不阻塞应用搜索。
func (a *Application) loadApplicationsAsync(ctx context.Context, cx *core.Scope, index *core.Signal[*search.Index]) {
	if a.loadApplications == nil {
		return
	}

	loadCtx, stop := context.WithCancel(ctx)
	cx.Cleanup(stop)
	go func() {
		defer stop()
		publish := func(entries []search.Entry) {
			// 在后台完成排序和转写；图线程只切换不可变索引。
			if loadCtx.Err() == nil {
				next := search.NewIndex(entries)
				cx.Post(func() { index.Set(next) })
			}
		}

		scanCtx, cancelScan := context.WithTimeout(loadCtx, 2*time.Second)
		applications, err := a.loadApplications(scanCtx)
		cancelScan()
		if loadCtx.Err() != nil {
			return
		}
		merged := mergeEntries(a.settings, applications)
		publish(merged)
		// 来源错误可能含用户路径，日志只报告可用数量。
		if err != nil && a.log != nil {
			a.log.Warn("部分本地搜索入口无法读取", "applications", len(applications), "available", len(merged))
		}
		if a.loadIcons == nil || len(applications) == 0 {
			return
		}

		iconCtx, cancelIcons := context.WithTimeout(loadCtx, 5*time.Second)
		withIcons := a.loadIcons(iconCtx, applications)
		cancelIcons()
		if loadCtx.Err() != nil {
			return
		}

		// 图标来源只补充图标，不能改变已发布的条目、排序与打开目标。
		icons := make(map[string]string, len(withIcons))
		for _, entry := range withIcons {
			if entry.Kind == search.Application && entry.IconDataURI != "" {
				icons[entry.ID] = entry.IconDataURI
			}
		}
		changed := false
		for i := range merged {
			entry := &merged[i]
			if uri := icons[entry.ID]; entry.Kind == search.Application && uri != "" && uri != entry.IconDataURI {
				entry.IconDataURI = uri
				changed = true
			}
		}
		if changed {
			publish(merged)
		}
	}()
}

// mergeEntries 合并设置与应用入口，按 ID 去重并按标题、ID 稳定排序。
func mergeEntries(settings, applications []search.Entry) []search.Entry {
	merged := make([]search.Entry, 0, len(settings)+len(applications))
	seen := make(map[string]struct{}, len(settings)+len(applications))
	for _, group := range [][]search.Entry{settings, applications} {
		for _, entry := range group {
			if _, ok := seen[entry.ID]; ok {
				continue
			}
			seen[entry.ID] = struct{}{}
			// 复制 Keywords，避免发布后的快照与来源共享可变数据。
			entry.Keywords = slices.Clone(entry.Keywords)
			merged = append(merged, entry)
		}
	}

	slices.SortFunc(merged, func(a, b search.Entry) int {
		if c := cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return merged
}

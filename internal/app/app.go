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
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const (
	appName       = "NSpark"
	appSettingsID = "nspark:settings"

	panelModeLauncher = "launcher"
	panelModeSettings = "settings"
	panelModePlugin   = "plugin"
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
	// pluginInstall 由正式组合根显式启用；未配置时安装界面只报告不可用。
	pluginInstall installflow.Options
}

// New 注入搜索与桌面依赖；本地安装必须由调用方额外显式配置。
// 安装配置只接受一份，旧调用保留未启用语义，不从插件清单猜测宿主能力。
func New(settings []search.Entry, loadApplications func(context.Context) ([]search.Entry, error),
	loadIcons func(context.Context, []search.Entry) []search.Entry, open func(search.Entry) error, log *slog.Logger,
	pluginOptions ...installflow.Options,
) *Application {
	var plugins installflow.Options
	if len(pluginOptions) == 1 {
		plugins = pluginOptions[0]
		plugins.Policy.Host.Capabilities = slices.Clone(plugins.Policy.Host.Capabilities)
	}

	return &Application{
		// 宿主保留自己的稳定入口，且不共享调用方的可变切片。
		settings: mergeEntries([]search.Entry{{
			ID: appSettingsID, Title: settingsview.Title, Kind: search.HostSetting,
			Keywords: []string{"应用设置", "通用设置", "主题", "外观", "preferences"},
		}}, settings),
		loadApplications: loadApplications,
		loadIcons:        loadIcons,
		open:             open,
		log:              log,
		pluginInstall:    plugins,
	}
}

// Run 在主线程进入 NSGo 事件循环。退出时 NSGo 释放窗口、托盘及快捷键。
func (a *Application) Run(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	// 文件 URL、相对路径和单实例交付交给 NSGo；这里只筛选本地插件包。
	// 单实例标识由 cmd/nspark/nsgo.yaml 构建注入，不在本轮注册系统文件关联。
	nsgo.Run(func(cx *core.Scope) { a.start(ctx, cx) }, nsgo.LaunchFiles(pluginLaunchFiles))
	return ctx.Err()
}

func (a *Application) start(ctx context.Context, cx *core.Scope) {
	desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
	stop := context.AfterFunc(ctx, func() { cx.Post(cx.Quit) })
	cx.Cleanup(func() { stop() })
	settingsview.ApplySavedAppearance(cx)

	// 应用和插件分别持有最后一次合法快照，合并 memo 保证任一来源更新时另一方不被覆盖。
	applicationIndex := core.NewSignal(cx, search.NewIndex(a.settings))
	pluginIndex := core.NewSignal(cx, search.NewIndex(nil))
	index := core.NewMemo(cx, func() *search.Index {
		return search.MergeIndexes(applicationIndex.Get(), pluginIndex.Get())
	})
	mode := core.NewSignal(cx, panelModeLauncher)
	var panel *mainPanel
	var runner *pluginRunner
	// 进入设置前释放内嵌会话：正文被替换后不应继续占用插件运行时。
	showSettings := func() {
		if runner != nil {
			runner.Exit()
		}
		showPanelMode(panel, mode, panelModeSettings)
	}
	showLauncher := func() { showPanelMode(panel, mode, panelModeLauncher) }
	settings, receivePackages, startupRefresh, installer := pluginSettingsOptions(
		ctx,
		cx,
		a.pluginInstall,
		a.log,
		showSettings,
		func(candidate *search.Index) { pluginIndex.Set(candidate) },
		func(id string) error {
			// 运行器在设置内容之后创建；详情打开回调只在其可用时建立会话。
			if runner == nil {
				return errPluginNotRunnable
			}
			return runner.Open(search.Entry{ID: "plugin:" + id, Kind: search.Plugin})
		},
		func(id string) {
			// 卸载回调只关闭同一插件的会话。
			if runner != nil {
				runner.CloseID(id)
			}
		},
	)
	key := newLauncherHotkey(cx, func() {
		if panel != nil {
			panel.Toggle()
		}
	})
	login := newLoginItem(cx)
	settings.Hotkey = key.options()
	settings.LaunchAtLogin = login.options()
	// 恢复期由设置页保存；信号让运行器在之后每次隐藏时读取最新值。
	recovery := core.NewSignal(cx, settingsview.ReadSavedPluginRecovery(cx))
	settings.PluginRecovery = settingsview.PluginRecoveryOptions{
		Value: recovery.Get, Change: recovery.Set,
	}
	showHotkeySettings := func() {
		settings.Section.Set(settingsview.SectionGeneral)
		showSettings()
	}
	// 托盘“插件管理”与设置侧栏同样直接定位到插件分组，并按相同规则刷新列表。
	showPlugins := func() {
		settings.Section.Set(settingsview.SectionPlugins)
		settingsview.RefreshPluginsOnSection(settings.Plugins)
		showSettings()
	}

	// 只创建一个 panel：启动器卡片和顶部栏始终是主面板，设置与插件只占正文。
	brand := core.MustParseSVG(brandSVG)
	runner = newPluginRunner(cx, pluginRunnerOptions{
		// 读取与建会话复用安装器的只读转交，不在图线程访问安装目录。
		Open: func(ctx context.Context, id, transactionID string) (pluginSession, error) {
			return pluginruntime.New(ctx, installer, id, transactionID, pluginruntime.Options{
				ManifestBytes: a.pluginInstall.Policy.ManifestBytes,
				BundleBytes:   a.pluginInstall.Policy.Limits.FileBytes,
			})
		},
		Lookup: func(id string) (catalog.Record, bool) {
			for _, record := range installer.Snapshot().Records {
				if record.Manifest.ID == id {
					return record.Clone(), true
				}
			}
			return catalog.Record{}, false
		},
		Mode: mode, Brand: brand, Log: a.log, Recovery: recovery.Get,
	})
	panel = openLauncherPanel(cx, a.panelContent(index.Get, brand, mode, settings, runner, showSettings, showLauncher,
		func() *mainPanel { return panel }))
	runner.Bind(panel.view)
	cx.Cleanup(runner.Close)
	// 关闭面板视为隐藏，保留托盘、快捷键和可复用的面板。
	panel.OnClosing(cx, func(e *desktop.WindowClosing) {
		e.Cancel()
		panel.Hide()
	})

	desktop.NewTray(cx, desktop.TrayOptions{
		Title: appName, Tooltip: appName, OnClick: panel.Focus,
		View: func(*core.Scope) core.Node {
			return core.SVGView{SVG: brand, Class: "w-full h-full"}
		},
		Menu: func() []desktop.MenuItem {
			items := []desktop.MenuItem{
				{Label: "打开 NSpark", OnSelect: panel.Focus},
				{Label: "插件管理", OnSelect: showPlugins},
				{Label: settingsview.Title, OnSelect: showSettings},
			}
			if status := key.trayStatus(); status != "" {
				items = append(items, desktop.MenuItem{Label: status, Disabled: true})
			}
			items = append(items, desktop.MenuItem{Label: "修改呼出快捷键", OnSelect: showHotkeySettings})
			return append(items, desktop.MenuItem{Separator: true}, desktop.MenuItem{Label: "退出 NSpark", OnSelect: cx.Quit})
		},
	})
	desktop.OnReopen(cx, panel.Focus)
	// 面板与托盘就绪后再加载开始菜单，避免阻塞首次显示。
	a.loadApplicationsAsync(ctx, cx, applicationIndex)
	panel.Focus()
	// 初次启动的文件会在注册时排队交付；放在首次面板聚焦之后，避免抢回设置焦点。
	desktop.OnOpenFiles(cx, func(paths []string) {
		if len(paths) > 0 {
			receivePackages(paths)
		}
	})
	// 文件交付回调注册后再排队刷新安装目录，让 NSGo 已缓存的首批文件优先进入准备流程。
	startupRefresh()
}

// launcherContent 构建启动器内容，并把宿主的真实窗口可见状态交给视图。
// 平台自动失焦隐藏不会经过打开回调，视图需要据此清空输入并保留最近使用。
func (a *Application) launcherContent(
	index func() *search.Index,
	brand *core.SVG,
	openSettings func(),
	content func() *launcher.Content,
	searchMode func() bool,
	runner *pluginRunner,
	cardLayout func(core.Bounds),
) func(*core.Scope) core.Node {
	return func(view *core.Scope) core.Node {
		window := desktop.CurrentWindow(view)
		return launcher.View(view, launcher.Options{
			Index:         index,
			Brand:         brand,
			OpenSettings:  openSettings,
			Content:       content,
			SearchMode:    searchMode,
			CardLayout:    cardLayout,
			Hide:          window.Hide,
			WindowVisible: window.Visible,
			Open: func(entry search.Entry) error {
				if entry.Kind == search.Plugin {
					// 未接入运行器（测试或旧组合）时保持静态发现语义，不进入平台打开器。
					if runner == nil {
						return errPluginNotRunnable
					}
					return runner.Open(entry)
				}
				if entry.Kind == search.HostSetting {
					if entry.ID != appSettingsID {
						return errors.New("app: unknown host setting")
					}
					if openSettings == nil {
						return errors.New("app: settings panel is unavailable")
					}
					openSettings()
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

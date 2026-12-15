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
	"github.com/nsgo-dev/nsgo/updater"

	"github.com/nspark-dev/nspark/internal/githubaccount"
	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/syncdata"
	"github.com/nspark-dev/nspark/internal/telemetry"
)

const (
	appName = "NSpark"
	// Version 是宿主版本，与 cmd/nspark/nsgo.yaml 的 version 保持一致。
	Version         = "0.1.0"
	appSettingsID   = "nspark:settings"
	appGeneralID    = "nspark:settings-general"
	appSyncID       = "nspark:settings-sync"
	appAppearanceID = "nspark:settings-appearance"
	appPluginsID    = "nspark:plugins"
	appMarketID     = "nspark:market"
	appAboutID      = "nspark:about"
	appCustomDataID = "nspark:settings-custom-data"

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
	// pluginSessions 与 pluginLookup 只供同包测试注入假会话和记录；
	// nil 时读取真实安装器并执行正式运行时。
	pluginSessions  pluginSessionOpener
	pluginLookup    func(string) (catalog.Record, bool)
	loadPluginIcons func(context.Context, []string, func(string, string))
	// automaticUpdateCheck 由正式组合根启用；测试默认关闭，避免访问真实目录网络。
	automaticUpdateCheck bool
	// durablePreferences 由正式组合根开启；测试默认保留注入的 NSGo 内存存储。
	durablePreferences bool
	// syncTargets 由正式组合根启用本机目标设置；不表示启用远端同步。
	syncTargets        bool
	syncCredentials    credentialVault
	githubClient       *githubaccount.Client
	telemetrySender    telemetry.Sender
	telemetryOSVersion string
	// openSettingsSection 在宿主设置入口被选中时切换到指定分组；nil 时
	// 仅“NSpark 设置”入口可用。
	openSettingsSection func(string)
	// openPluginEntry 由宿主设置，负责按清单单例标记复用或新建插件实例；
	// nil 时直接交给当前启动器运行器。
	openPluginEntry func(search.Entry) error
	// contextEntries 返回剪贴板内容匹配的入口；launcherShown 在窗口显示时刷新内容。
	contextEntries func() []search.Entry
	// queryEntries 返回 over/regex 入口按当前查询文本匹配的结果；没有剪贴板
	// 上下文时由启动器调用。
	queryEntries     func(string) []search.Entry
	launcherShown    func()
	pasteClipboard   func(core.PasteEvent)
	clipboardPreview func() *search.Input
	clipboardActive  func() bool
	clipboardPending func() bool
	dismissClipboard func()
	// dynamicQuery 在已提交查询变化时驱动隐藏会话的动态搜索；nil 时禁用。
	dynamicQuery func(string)
	// dynamicEntries 返回当前查询已经到达的动态结果；读取其中的信号可更新结果区。
	dynamicEntries func() []search.Entry
	// openDynamicResult 处理动态结果的选择；nil 时返回不可用错误。
	openDynamicResult func(search.Entry) error
}

// EnableAutomaticUpdateCheck 允许启动后按用户设置检查插件更新。
// 只有正式组合根调用；关闭时不会发起目录请求，手动打开市场仍可刷新。
func (a *Application) EnableAutomaticUpdateCheck() {
	a.automaticUpdateCheck = true
}

// EnablePreferencePersistence 为六项主应用偏好启用受检、整份提交的本机存储。
func (a *Application) EnablePreferencePersistence() {
	a.durablePreferences = true
}

// EnableSyncTargetSettings 开放本机目标与凭据设置，不启用后台同步。
func (a *Application) EnableSyncTargetSettings() {
	a.syncTargets = true
	a.settings = mergeEntries(a.settings, []search.Entry{{
		ID: appSyncID, Title: "同步设置", Kind: search.HostSetting,
		Keywords: []string{"WebDAV", "GitHub", "同步目标"},
	}, {
		ID: appCustomDataID, Title: "自定义数据", Kind: search.HostSetting,
		Keywords: []string{"指令", "别名", "密钥", "令牌", "秘密"},
	}})
}

// EnableGitHubAccount 启用 GitHub Device Flow；client 不持有用户令牌。
func (a *Application) EnableGitHubAccount(client *githubaccount.Client) {
	a.githubClient = client
}

// SetTelemetrySender 注入可选的匿名统计传输适配器和系统大版本。
func (a *Application) SetTelemetrySender(sender telemetry.Sender, osVersion string) {
	a.telemetrySender = sender
	a.telemetryOSVersion = osVersion
}

func (a *Application) startTelemetry(ctx context.Context, cx *core.Scope) (*telemetry.Manager, settingsview.TelemetryOptions) {
	manager, err := telemetry.New(ctx, cx.Storage(), a.telemetrySender, telemetry.Options{
		Disabled:  !settingsview.ReadSavedTelemetry(cx),
		OSVersion: a.telemetryOSVersion,
	})
	if err != nil {
		if a.log != nil {
			a.log.Warn("匿名统计初始化失败；统计设置暂不可用")
		}
		return nil, settingsview.TelemetryOptions{}
	}
	cx.Cleanup(manager.Close)
	enabled := core.NewSignal(cx, manager.Enabled())
	return manager, settingsview.TelemetryOptions{
		Value: enabled.Get,
		Change: func(next bool) {
			manager.SetEnabled(next)
			enabled.Set(manager.Enabled())
		},
		SenderConfigured: a.telemetrySender != nil,
		ResetID:          func() error { return manager.ResetInstallID(cx.Storage()) },
	}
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
		settings: mergeEntries([]search.Entry{
			{
				ID: appSettingsID, Title: settingsview.Title, Kind: search.HostSetting,
				Keywords: []string{"应用设置", "preferences"},
			},
			{
				ID: appGeneralID, Title: "通用设置", Kind: search.HostSetting,
				Keywords: []string{"快捷键", "开机启动", "插件恢复", "匿名统计"},
			},
			{
				ID: appAppearanceID, Title: "外观设置", Kind: search.HostSetting,
				Keywords: []string{"主题", "外观", "窗口材质"},
			},
			{
				ID: appPluginsID, Title: "插件管理", Kind: search.HostSetting,
				Keywords: []string{"已安装插件", "插件列表"},
			},
			{
				ID: appMarketID, Title: "插件市场", Kind: search.HostSetting,
				Keywords: []string{"插件目录", "发现插件", "github"},
			},
			{
				ID: appAboutID, Title: "关于 NSpark", Kind: search.HostSetting,
				Keywords: []string{"版本", "更新", "诊断"},
			},
		}, settings),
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
	// .nspp 关联由 cmd/nspark/nsgo.yaml 的 file_types 声明、安装程序注册；
	// 运行中的应用不写系统关联，单实例交付同样来自 NSGo 的构建配置。
	nsgo.Run(func(cx *core.Scope) { a.start(ctx, cx) }, nsgo.LaunchFiles(pluginLaunchFiles))
	return ctx.Err()
}

// start 返回与系统打开文件事件共用的插件包接收入口，只能在应用图线程调用。
func (a *Application) start(ctx context.Context, cx *core.Scope) func([]string) {
	startedAt := time.Now()
	desktop.SetShutdownMode(cx, desktop.ShutdownOnExplicit)
	stop := context.AfterFunc(ctx, func() { cx.Post(cx.Quit) })
	cx.Cleanup(func() { stop() })
	if a.durablePreferences {
		if err := settingsview.BindLocalPreferences(cx); err != nil && a.log != nil {
			a.log.Warn("主应用偏好持久化不可用；保留文件并拒绝覆盖")
		}
	}
	settingsview.ApplySavedAppearance(cx)

	// 应用和插件分别持有最后一次合法快照，合并 memo 保证任一来源更新时另一方不被覆盖。
	applicationIndex := core.NewSignal(cx, search.NewIndex(a.settings))
	pluginIndex := core.NewSignal(cx, search.NewIndex(nil))
	staticIndex := core.NewMemo(cx, func() *search.Index {
		return search.MergeIndexes(applicationIndex.Get(), pluginIndex.Get())
	})
	brand := core.MustParseSVG(brandSVG)
	host := &launcherHost{
		app: a, cx: cx, index: staticIndex.Get, brand: brand, log: a.log,
		lastPluginError: core.NewSignal(cx, ""),
	}
	telemetryManager, telemetrySettings := a.startTelemetry(ctx, cx)
	host.telemetry = telemetryManager
	pluginOptions := a.pluginInstall
	if pluginOptions.RunDataMigration == nil {
		pluginOptions.RunDataMigration = host.runDataMigration
	}
	var telemetryRecords []func(telemetry.Event)
	if telemetryManager != nil {
		telemetryRecords = append(telemetryRecords, func(event telemetry.Event) {
			_ = telemetryManager.Record(event)
		})
	}
	settings, receivePackages, startupRefresh, installer, market := pluginSettingsOptions(
		ctx, cx, pluginOptions, a.log, host.showSettings,
		func(candidate *search.Index) { pluginIndex.Set(candidate) },
		host.openPlugin, host.closePlugin, telemetryRecords...,
	)
	var syncHost *syncTargetHost
	if a.syncTargets {
		syncHost = newSyncTargetHost(cx, a.syncCredentials)
		syncHost.installer = installer
		// 空指针存入接口后不再等于 nil，会误启用设备登录并遮住手动配置。
		if a.githubClient != nil {
			syncHost.githubClient = a.githubClient
		}
		host.index = syncHost.indexWithAliases(staticIndex.Get)
	}
	host.installer = installer
	a.loadPluginIcons = func(ctx context.Context, ids []string, publish func(string, string)) {
		loadPluginGridIcons(ctx, ids, installer.Snapshot().Records, installer.LoadInstalledThumbnail, publish)
	}
	host.permissionPromptsFor(cx)
	host.grantRevision = core.NewSignal(cx, uint64(0))
	settings.Plugins.CapabilityGrants = host.pluginCapabilityGrants
	// 动态搜索只读取已发布的 enabled 快照；隐藏会话与结果都归应用作用域。
	host.dynamicSearch = newDynamicSearchHost(cx, dynamicSearchOptions{
		Log: a.log, Open: host.openDynamicSession, Mount: host.mountDynamicSession,
		Records: func() []catalog.Record {
			if settings.Plugins.State == nil {
				return nil
			}
			records := core.Untracked(cx, settings.Plugins.State).Records
			return slices.DeleteFunc(records, func(record catalog.Record) bool {
				return host.pluginMigrationActive(record.Manifest.ID)
			})
		},
		Grants: func(id string, declared []string) []string {
			return settingsview.ReadPluginGrants(cx, id, declared)
		},
		Enter: host.openPluginEntry,
	})
	cx.Cleanup(host.dynamicSearch.Close)
	host.noUIEntries = newNoUIEntryHost(cx, a.log, host.openNoUISession, host.mountDynamicSession)
	host.noUIEntries.onError = host.lastPluginError.Set
	cx.Cleanup(host.noUIEntries.Close)
	// 禁用、卸载或更新后立即释放对应隐藏会话，旧查询结果不再展示。
	if settings.Plugins.State != nil {
		cx.Run(func() {
			cx.Effect(func() {
				state := settings.Plugins.State()
				host.dynamicSearch.SyncRecords(state.Records)
				host.noUIEntries.SyncRecords(state.Records)
			})
		})
	}
	key := newLauncherHotkey(cx, host.toggle)
	login := newLoginItem(cx)
	settings.Hotkey = key.options()
	if a.durablePreferences {
		settings.ApplyPreferences = key.applyPreferences
	}
	if syncHost != nil {
		syncHost.applyPreferences = settings.ApplyPreferences
		settings.SyncTarget = syncHost.options()
		settings.CustomData = syncHost.customDataOptions()
	}
	settings.LaunchAtLogin = login.options()
	// 恢复期由设置页保存；信号让运行器在之后每次隐藏时读取最新值。
	recovery := core.NewSignal(cx, settingsview.ReadSavedPluginRecovery(cx))
	host.recovery = recovery.Get
	settings.PluginRecovery = settingsview.PluginRecoveryOptions{
		Value: recovery.Get, Change: recovery.Set,
	}
	// 自动粘贴窗口来自设置；宿主在每次唤起时读取最新值。
	autoPaste := core.NewSignal(cx, settingsview.ReadSavedAutoPaste(cx))
	settings.AutoPaste = settingsview.AutoPasteOptions{
		Value: autoPaste.Get, Change: autoPaste.Set,
	}
	host.autoPaste = autoPaste.Get
	// 自动检查开关只影响启动后的市场查询；手动打开市场仍可刷新。
	updates := core.NewSignal(cx, settingsview.ReadSavedPluginUpdateCheck(cx))
	settings.PluginUpdates = settingsview.PluginUpdateOptions{
		Value: updates.Get, Change: updates.Set,
	}
	cx.Effect(func() {
		recovery.Set(settingsview.ReadSavedPluginRecovery(cx))
		autoPaste.Set(settingsview.ReadSavedAutoPaste(cx))
		updates.Set(settingsview.ReadSavedPluginUpdateCheck(cx))
	})
	settings.Telemetry = telemetrySettings
	settings.About = settingsview.AboutOptions{
		Version: func() string { return Version }, Icon: brand,
		StartedAt:    startedAt,
		CheckUpdates: func() { updater.Check(cx) },
		// 最近一次插件失败由各运行器写入宿主信号，诊断导出和关于页据此展示。
		LastPluginError: host.lastPluginError.Get,
	}
	// 搜索入口按目标分组打开同一唯一设置实例，避免只落到默认页。
	a.openSettingsSection = func(section string) {
		settings.Section.Set(section)
		host.showSettings()
	}
	// 首次启动器必须拿到已完成热键、登录项与恢复期接线的选项副本。
	host.settings = settings
	showHotkeySettings := func() {
		settings.Section.Set(settingsview.SectionGeneral)
		host.showSettings()
	}
	// 托盘“插件管理”与设置侧栏同样直接定位到插件分组，并按相同规则刷新列表。
	showPlugins := func() {
		settings.Section.Set(settingsview.SectionPlugins)
		settingsview.RefreshPluginsOnSection(settings.Plugins)
		host.showSettings()
	}

	// 选项与安装器就绪后再创建首个启动器，正文读取的插件状态保持完整。
	// 剪贴板序列号轮询只在应用级启动一次，供自动粘贴判断新鲜度。
	host.watchClipboard()
	host.current = host.newLauncher()

	desktop.NewTray(cx, desktop.TrayOptions{
		Title: appName, Tooltip: appName, OnClick: host.focus,
		View: func(*core.Scope) core.Node {
			return core.SVGView{SVG: brand, Class: "w-full h-full"}
		},
		Menu: func() []desktop.MenuItem {
			items := []desktop.MenuItem{
				{Label: "打开 NSpark", OnSelect: host.focus},
				{Label: "插件管理", OnSelect: showPlugins},
				{Label: settingsview.Title, OnSelect: host.showSettings},
			}
			if status := key.trayStatus(); status != "" {
				items = append(items, desktop.MenuItem{Label: status, Disabled: true})
			}
			items = append(items, desktop.MenuItem{Label: "修改呼出快捷键", OnSelect: showHotkeySettings})
			return append(items, desktop.MenuItem{Separator: true}, desktop.MenuItem{Label: "退出 NSpark", OnSelect: cx.Quit})
		},
	})
	desktop.OnReopen(cx, host.focus)
	// 面板与托盘就绪后再加载开始菜单，避免阻塞首次显示。
	a.loadApplicationsAsync(ctx, cx, applicationIndex)
	host.focus()
	bindPluginLaunch(cx, receivePackages, startupRefresh)
	// 正式组合根才启用自动检查；测试不访问真实目录，手动市场刷新仍独立可用。
	if a.automaticUpdateCheck {
		market.startupRefresh(updates.Get)
	}
	return receivePackages
}

// 首次面板聚焦后再注册文件交付，避免抢回设置焦点。
func bindPluginLaunch(cx *core.Scope, receivePackages func([]string), startupRefresh func()) {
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
	mainPanel func() *mainPanel,
	recent *core.Signal[[]search.Entry],
) func(*core.Scope) core.Node {
	return func(view *core.Scope) core.Node {
		window := desktop.CurrentWindow(view)
		return launcher.View(view, launcher.Options{
			Index:           index,
			LoadPluginIcons: a.loadPluginIcons,
			Recent:          recent,
			Brand:           brand,
			OpenSettings:    openSettings,
			Content:         content,
			SearchMode:      searchMode,
			CardLayout:      cardLayout,
			ContextEntries: func() []search.Entry {
				if a.contextEntries == nil {
					return nil
				}
				return a.contextEntries()
			},
			QueryEntries: func(text string) []search.Entry {
				if a.queryEntries == nil {
					return nil
				}
				return a.queryEntries(text)
			},
			OnQuery: func(text string) {
				if a.dynamicQuery != nil {
					a.dynamicQuery(text)
				}
			},
			DynamicEntries: func() []search.Entry {
				if a.dynamicEntries == nil {
					return nil
				}
				return a.dynamicEntries()
			},
			OnShown:        a.launcherShown,
			OnHidden:       a.dismissClipboard,
			PasteClipboard: a.pasteClipboard,
			ClipboardPreview: func() *search.Input {
				if a.clipboardPreview == nil {
					return nil
				}
				return a.clipboardPreview()
			},
			ClipboardActive: func() bool {
				if a.clipboardActive == nil {
					return false
				}
				return a.clipboardActive()
			},
			DismissClipboard: a.dismissClipboard,
			ClipboardPending: a.clipboardPending,
			Detached:         func() bool { return mainPanel() != nil && mainPanel().detached.Get() },
			Hide:             window.Hide,
			WindowVisible:    window.Visible,
			Open: func(entry search.Entry) error {
				// 动态结果先交给产生它的隐藏会话；插件决定是否进入页面。
				if entry.Dynamic != nil {
					if a.openDynamicResult == nil {
						return errDynamicSearchUnavailable
					}
					return a.openDynamicResult(entry)
				}
				if entry.Kind == search.Plugin {
					// 宿主入口负责显式单例复用；未接线时退回当前启动器运行器。
					if a.openPluginEntry != nil {
						return a.openPluginEntry(entry)
					}
					// 未接入运行器（测试或旧组合）时保持静态发现语义，不进入平台打开器。
					if runner == nil {
						return errPluginNotRunnable
					}
					return runner.Open(entry)
				}
				if entry.Kind == search.HostSetting {
					switch entry.ID {
					case appSettingsID:
						if openSettings == nil {
							return errors.New("app: settings panel is unavailable")
						}
						openSettings()
					case appGeneralID, appSyncID, appAppearanceID, appPluginsID, appMarketID, appAboutID, appCustomDataID:
						if a.openSettingsSection == nil {
							return errors.New("app: settings sections are unavailable")
						}
						sections := map[string]string{
							appGeneralID:    settingsview.SectionGeneral,
							appSyncID:       settingsview.SectionSync,
							appAppearanceID: settingsview.SectionAppearance,
							appPluginsID:    settingsview.SectionPlugins,
							appMarketID:     settingsview.SectionMarket,
							appAboutID:      settingsview.SectionAbout,
							appCustomDataID: settingsview.SectionCustomData,
						}
						a.openSettingsSection(sections[entry.ID])
					default:
						return errors.New("app: unknown host setting")
					}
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

// indexWithAliases 只订阅可同步的静态入口别名。开始菜单 ID 含本机路径，不能作为跨设备目标。
func (host *syncTargetHost) indexWithAliases(base func() *search.Index) func() *search.Index {
	aliases := core.NewMemoFunc(host.owner, func() []syncdata.Alias {
		state := host.customDataState.Get()
		if !state.Ready {
			return nil
		}
		return state.View.Aliases
	}, slices.Equal[[]syncdata.Alias])
	return core.NewMemo(host.owner, func() *search.Index {
		keywords := make(map[string][]string)
		for _, alias := range aliases.Get() {
			if !alias.Enabled {
				continue
			}
			switch prefix, _, _ := strings.Cut(alias.Target, ":"); prefix {
			case "nspark", "setting", "plugin":
				keywords[alias.Target] = append(keywords[alias.Target], alias.Alias)
			}
		}
		return base().WithKeywordsByID(keywords)
	}).Get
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

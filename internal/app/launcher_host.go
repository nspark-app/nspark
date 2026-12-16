package app

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"golang.org/x/mod/semver"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/telemetry"
)

// launcherInstance 保存一次启动器窗口及其独立的插件运行器。
// 分离后同一实例继续承载插件窗口，不再属于当前启动器。
type launcherInstance struct {
	panel  *mainPanel
	mode   *core.Signal[string]
	runner *pluginRunner
}

// launcherHost 管理当前启动器与所有仍存活的窗口。
// 所有方法只在图线程调用；窗口关闭时通过视图清理移除实例。
type launcherHost struct {
	app   *Application
	cx    *core.Scope
	index func() *search.Index
	brand *core.SVG
	log   *slog.Logger
	// installer 在插件设置初始化后可用；在此之前打开插件会明确失败。
	installer *installflow.Installer
	// telemetry 只接收最小的插件使用事件；发送失败不能影响插件打开。
	telemetry *telemetry.Manager
	// settings 是所有启动器共享的内置设置选项；安装器与预览状态只有一份。
	settings settingsview.Options
	recovery func() time.Duration

	// recent 不归属任一窗口；分离后新建启动器仍保留本次运行的成功打开记录。
	recent *core.Signal[[]search.Entry]
	// lastPluginError 记录最近一次插件失败文案（含稳定错误码），供诊断导出。
	lastPluginError *core.Signal[string]
	// clipboard 保存本次唤起的粘贴内容，分离后由新的启动器复用信号。
	clipboard *core.Signal[*launcherClipboard]
	// cancelClipboard 使上一轮异步读取、文件检查和图片转换失效，只在图线程调用。
	cancelClipboard    context.CancelFunc
	clipboardImageSlot chan struct{}
	// autoPaste 返回自动粘贴窗口；nil 或 0 表示关闭。
	autoPaste func() time.Duration
	// lastClipboardChange 是轮询观察到的最近一次剪贴板变化时间，仅图线程读写。
	lastClipboardChange  time.Time
	clipboardChangeCount int64
	clipboardCountKnown  bool
	// dynamicSearch 管理 mainPush 隐藏会话；未接线时为 nil。
	dynamicSearch *dynamicSearchHost
	// noUIEntries 管理显式触发、限时运行的一次性无界面入口。
	noUIEntries *noUIEntryHost
	current     *launcherInstance
	live        []*launcherInstance
	// settingsSession 登记唯一内置设置实例，无论它嵌在启动器还是独立窗口。
	settingsSession   *settingsSession
	permissionPrompts *permissionPromptHost
	// 第一次敏感授权写入存储后，实例会在后台完成自己的授权更新。
	grantRevision *core.Signal[uint64]
	// migrating 只由图线程读写，阻止迁移窗口期间再次启动目标插件。
	migrating map[string]struct{}
}

// launcherClipboard 是启动器用于内容匹配的剪贴板快照。
// 图片或文件存在时优先于文本；Text 用于 over/regex 入口匹配和搜索栏文字预览。
type launcherClipboard struct {
	Pending  bool
	Text     string
	ImagePNG []byte
	Files    []search.InputFile
}

// newLauncher 创建一个隐藏的启动器窗口；窗口与其运行器由此实例独占。
func (h *launcherHost) newLauncher() *launcherInstance {
	if h.recent == nil {
		h.cx.Run(func() { h.recent = core.NewSignalFunc[[]search.Entry](h.cx, nil, nil) })
	}
	if h.lastPluginError == nil {
		h.cx.Run(func() { h.lastPluginError = core.NewSignal(h.cx, "") })
	}
	if h.clipboard == nil {
		h.clipboardImageSlot = make(chan struct{}, 1)
		h.cx.Run(func() {
			h.clipboard = core.NewSignal(h.cx, &launcherClipboard{})
			h.app.contextEntries = core.NewMemoFunc(h.cx, h.matchClipboardEntries, nil).Get
		})
	}
	h.app.queryEntries = h.queryEntries
	h.app.clipboardPreview = h.clipboardPreview
	h.app.clipboardActive = func() bool { return h.clipboard.Get().active() }
	h.app.clipboardPending = func() bool { return h.clipboard.Get().Pending }
	inst := &launcherInstance{mode: core.NewSignal(h.cx, panelModeLauncher)}
	h.app.launcherShown = func() {
		if h.current == inst && inst.mode.GetUntracked() == panelModeLauncher {
			h.refreshClipboard()
		}
	}
	h.app.dismissClipboard = func() {
		if h.current == inst {
			h.setClipboardContext(launcherClipboard{})
		}
	}
	h.app.pasteClipboard = h.pasteClipboard
	// 只有当前启动器的输入驱动动态搜索；分离或旧窗口的隐藏复位不覆盖结果。
	h.app.dynamicQuery = func(text string) {
		if h.current != inst || h.dynamicSearch == nil || h.clipboard.GetUntracked().active() {
			return
		}
		h.dynamicSearch.SetQuery(text)
	}
	h.app.dynamicEntries = func() []search.Entry {
		if h.dynamicSearch == nil {
			return nil
		}
		return h.dynamicSearch.Entries()
	}
	h.app.openDynamicResult = h.openDynamicResult
	inst.runner = newPluginRunner(h.cx, pluginRunnerOptions{
		Open:   h.openSession,
		Lookup: h.lookup,
		Mode:   inst.mode, Brand: h.brand, Log: h.log, Recovery: h.recovery,
		Update: h.latestUpdate, OpenUpdate: h.showPluginUpdates,
		InstallUpdate: h.installPluginUpdate, UpdateAllowed: h.pluginUpdateAllowed,
		OnError: func(message string) { h.lastPluginError.Set(message) },
		Permissions: func(id string, declared []string) pluginPermissionSnapshot {
			return readPluginPermissionSnapshot(h.cx, id, declared)
		},
	})
	// 搜索结果与设置打开都经同一入口判断显式单例。
	h.app.openPluginEntry = h.openPluginEntry
	content := h.app.panelContent(
		h.index, h.brand, inst.mode, h.settings, inst.runner,
		h.showSettings, h.showLauncher,
		func() *mainPanel { return inst.panel }, h.recent,
	)
	inst.panel = openLauncherPanel(h.cx, func(view *core.Scope) core.Node {
		view.Effect(func() {
			if inst.mode.Get() != panelModeLauncher && h.current == inst {
				h.dynamicSearch.cancelSelection()
			}
		})
		// 清理与关闭处理必须登记在窗口内容作用域上；在构造回调外调用
		// Scope.Cleanup 会落到当前调用者的作用域，窗口关闭时不会执行。
		view.Cleanup(func() {
			inst.runner.Close()
			h.remove(inst)
		})
		if window := desktop.CurrentWindow(view); window != nil {
			// 启动器关闭只隐藏；独立窗口关闭结束自己的会话，不退出宿主。
			window.OnClosing(view, func(e *desktop.WindowClosing) {
				if inst.panel.Detached() {
					return
				}
				e.Cancel()
				inst.panel.Hide()
			})
		}
		return content(view)
	})
	inst.panel.keepVisibleOnBlur = func() bool {
		state := h.settings.SyncTarget.GitHub.State
		if state == nil {
			return false
		}
		account := state()
		return account.Busy && !account.Authenticated
	}
	inst.panel.onSettingsChanged = h.trackSettings
	inst.runner.Bind(inst.panel.view)
	inst.runner.BindChrome(
		func() bool { return inst.panel.detached.Get() },
		inst.panel.closeDetached,
		func() { h.detach(inst) },
	)
	h.live = append(h.live, inst)
	return inst
}

// openSession 读取固定已安装版本并建立真实运行会话；测试可替换 Application 的入口。
func (h *launcherHost) openSession(ctx context.Context, id, transactionID string) (pluginSession, error) {
	if h.app.pluginSessions != nil {
		return h.app.pluginSessions(ctx, id, transactionID)
	}
	if h.installer == nil {
		return nil, errors.New("app: plugin installer unavailable")
	}
	// 授权快照由图线程读取；缺失快照按空名单处理，避免扩大权限。
	granted, _ := ctx.Value(grantedCapabilitiesContextKey{}).([]string)
	pending, _ := ctx.Value(pendingCapabilitiesContextKey{}).([]string)
	policyVersion, _ := ctx.Value(capabilityPolicyVersionContextKey{}).(uint64)
	if granted == nil {
		granted = []string{}
	}
	entryCode, _ := ctx.Value(entryCodeContextKey{}).(string)
	entryParams, _ := ctx.Value(entryParamsContextKey{}).(map[string]string)
	entryInput, _ := ctx.Value(entryInputContextKey{}).(*pluginruntime.EntryInput)
	return pluginruntime.New(ctx, h.installer, id, transactionID, pluginruntime.Options{
		ManifestBytes:       h.app.pluginInstall.Policy.ManifestBytes,
		BundleBytes:         h.app.pluginInstall.Policy.Limits.FileBytes,
		GrantedCapabilities: granted,
		PendingCapabilities: pending,
		PolicyVersion:       policyVersion,
		ConfirmCapability:   h.confirmCapability,
		CapabilitiesChanged: h.capabilitiesChanged,
		Storage:             h.installer,
		EntryCode:           entryCode,
		EntryParams:         entryParams,
		EntryInput:          entryInput,
	})
}

func (h *launcherHost) confirmCapability(
	ctx context.Context,
	identity pluginruntime.Identity,
	name string,
	policyVersion uint64,
) (pluginruntime.CapabilityDecision, error) {
	if h == nil || h.permissionPrompts == nil {
		return pluginruntime.CapabilityCanceled, errPermissionPromptUnavailable
	}
	return h.permissionPrompts.Confirm(ctx, identity, name, policyVersion)
}

// pluginIconLoader 在图线程固定分离时的安装记录，后台只读取这次事务的图标。
func (h *launcherHost) pluginIconLoader(id string) func(context.Context) (string, error) {
	installer := h.installer
	if installer == nil {
		return nil
	}
	record, ok := h.lookup(id)
	if !ok || record.Manifest.Icon == "" {
		return nil
	}
	return func(ctx context.Context) (string, error) {
		return installer.LoadInstalledIcon(ctx, record)
	}
}

// lookup 返回已安装记录；测试可替换 Application 的入口。
func (h *launcherHost) lookup(id string) (catalog.Record, bool) {
	if h.app.pluginLookup != nil {
		return h.app.pluginLookup(id)
	}
	if h.installer == nil {
		return catalog.Record{}, false
	}
	for _, record := range h.installer.Snapshot().Records {
		if record.Manifest.ID == id {
			return record.Clone(), true
		}
	}
	return catalog.Record{}, false
}

// latestUpdate 返回当前插件在最近市场快照中的更高版本；只读展示快照。
func (h *launcherHost) latestUpdate(id string) (market.Entry, bool) {
	if h.settings.Market.State == nil || id == "" {
		return market.Entry{}, false
	}
	record, ok := h.lookup(id)
	if !ok {
		return market.Entry{}, false
	}
	for _, entry := range h.settings.Market.State().Entries {
		if entry.ID == id && semver.Compare("v"+entry.Version, "v"+record.Manifest.Version) > 0 {
			return entry, true
		}
	}

	return market.Entry{}, false
}

// pluginUpdateAllowed 复用市场的忙碌与预览门槛，标题栏不能发起重复下载。
func (h *launcherHost) pluginUpdateAllowed(entry market.Entry) bool {
	if !entry.SupportsPlatform("windows") {
		return false
	}
	if h.settings.Market.Install == nil || h.settings.Market.State == nil || h.settings.Plugins.State == nil {
		return false
	}
	state := h.settings.Plugins.State()
	marketState := h.settings.Market.State()
	return !marketState.Refreshing() && marketState.Installing == "" && !state.Busy() && state.Preview == nil &&
		!state.RecoveryRequired && state.Phase != installflow.Unavailable &&
		state.Phase != installflow.CleanupFailed && state.Phase != installflow.Closed
}

// showPluginUpdates 在独立设置中定位市场，不挤掉当前内嵌插件或改变其输入状态。
func (h *launcherHost) showPluginUpdates() {
	h.openUpdateSettings(settingsview.SectionMarket)
}

// installPluginUpdate 只发起用户选择的下载与预览；旧会话在确认前继续运行。
func (h *launcherHost) installPluginUpdate(entry market.Entry) {
	if !h.pluginUpdateAllowed(entry) {
		return
	}
	h.openUpdateSettings(settingsview.SectionPlugins)
	h.settings.Market.Install(entry.Clone())
}

func (h *launcherHost) openUpdateSettings(section string) {
	if h.settings.Section != nil {
		h.settings.Section.Set(section)
	}
	if session := h.settingsSession; session != nil && session.window != nil && !session.window.Closed() {
		session.window.Focus()
		return
	}
	// 内嵌插件不能与设置共享正文槽；只有明确更新动作才单独打开设置。
	current := h.settingsSession
	if current != nil && current.detach != nil {
		current.detach()
		return
	}
	if current == nil {
		current = newSettingsSession(h.cx, h.settings, func() {
			if h.settingsSession != current {
				return
			}
			h.settingsSession = nil
			if h.settings.Plugins.Cancel != nil {
				h.settings.Plugins.Cancel()
			}
		})
		h.settingsSession = current
	}
	openDetachedSettings(h.cx, h.brand, current)
}

// ensure 返回可用的启动器；不存在或已关闭时按需创建。
func (h *launcherHost) ensure() *launcherInstance {
	if h.current != nil && h.current.panel != nil && h.current.panel.Window != nil &&
		!h.current.panel.Window.Closed() {
		return h.current
	}
	h.current = h.newLauncher()
	return h.current
}

// focus 显示启动器；托盘、重开与快捷键都走此入口。
func (h *launcherHost) focus() {
	h.ensure().panel.Focus()
}

// toggle 在显示与隐藏之间切换启动器。
func (h *launcherHost) toggle() {
	h.ensure().panel.Toggle()
}

// showLauncher 结束正文并回到搜索；没有可用启动器时创建新的。
func (h *launcherHost) showLauncher() {
	inst := h.ensure()
	showPanelMode(inst.panel, inst.mode, panelModeLauncher)
}

// showSettings 打开唯一内置设置；已有独立窗口时只聚焦，不再创建第二份。
func (h *launcherHost) showSettings() {
	if session := h.settingsSession; session != nil {
		if window := session.window; window != nil && !window.Closed() {
			window.Focus()
			return
		}
	}
	inst := h.ensure()
	inst.runner.Exit()
	showPanelMode(inst.panel, inst.mode, panelModeSettings)
}

// openPlugin 在当前启动器内打开已安装插件；没有启动器时先创建一个。
func (h *launcherHost) openPlugin(id string) error {
	if h.pluginMigrationActive(id) {
		return errPluginMigrationActive
	}
	inst := h.ensure()
	if record, ok := h.lookup(id); ok && record.Manifest.Singleton {
		entry := search.Entry{ID: "plugin:" + id, Kind: search.Plugin}
		if reused, err := h.focusRunning(id, entry); reused {
			return err
		}
	}
	return h.openInto(inst, search.Entry{ID: "plugin:" + id, Kind: search.Plugin})
}

// openPluginEntry 打开插件入口；清单声明 singleton 时更新并聚焦已有实例。
func (h *launcherHost) openPluginEntry(entry search.Entry) error {
	id, _ := splitPluginEntryID(entry.ID)
	if h.pluginMigrationActive(id) {
		return errPluginMigrationActive
	}
	record, ok := h.lookup(id)
	if !ok || !record.Enabled {
		return errPluginNotRunnable
	}
	payload, err := pluginEntryData(record, entry)
	if err != nil {
		return err
	}
	if payload.runWithoutUI {
		if h.noUIEntries == nil {
			return errPluginNoUIUnavailable
		}
		permissions := readPluginPermissionSnapshot(h.cx, id, record.Manifest.Capabilities)
		if err := h.noUIEntries.Start(record, payload, permissions); err != nil {
			return err
		}
		h.recordPluginUse(entry)
		if h.current != nil && h.current.panel != nil && h.current.panel.Visible() {
			h.current.panel.Hide()
		}
		return nil
	}
	if record.Manifest.Singleton {
		if reused, err := h.focusRunning(id, entry); reused {
			return err
		}
	}
	return h.openInto(h.ensure(), entry)
}

// focusRunning 更新并聚焦正在加载/运行指定插件的实例。
// 返回 false 表示没有可复用实例，调用方继续正常打开。
func (h *launcherHost) focusRunning(id string, entry search.Entry) (bool, error) {
	for _, inst := range h.live {
		if inst.runner == nil || !inst.runner.RunsPlugin(id) {
			continue
		}
		if inst.panel != nil {
			inst.panel.Focus()
		}
		if err := inst.runner.UpdateEntry(entry); err != nil {
			return true, err
		}
		h.recordPluginUse(entry)
		return true, nil
	}
	return false, nil
}

// openInto 在指定启动器内打开入口，并在窗口隐藏时聚焦。
func (h *launcherHost) openInto(inst *launcherInstance, entry search.Entry) error {
	if err := inst.runner.Open(entry); err != nil {
		return err
	}
	h.recordPluginUse(entry)
	if !inst.panel.Visible() {
		inst.panel.Focus()
	}
	return nil
}

// recordPluginUse 在宿主接受打开请求后记录一次使用事件，不读取输入、搜索词或文件内容。
func (h *launcherHost) recordPluginUse(entry search.Entry) {
	if h == nil || h.telemetry == nil {
		return
	}
	id, _ := splitPluginEntryID(entry.ID)
	record, ok := h.lookup(id)
	if !ok {
		return
	}
	_ = h.telemetry.Record(telemetry.Event{
		Type:          telemetry.EventUse,
		PluginID:      record.Manifest.ID,
		PluginVersion: record.Manifest.Version,
	})
}

// closePlugin 在卸载前结束所有实例与隐藏会话；独立窗口随对应实例关闭。
func (h *launcherHost) closePlugin(id string) {
	h.closePluginSessions(id)
}

func (h *launcherHost) closePluginSessions(id string) []<-chan struct{} {
	var done []<-chan struct{}
	for _, inst := range slices.Clone(h.live) {
		if inst.runner != nil && inst.runner.CurrentID() == id && inst.runner.session != nil {
			done = append(done, inst.runner.session.Done())
		}
		inst.runner.CloseID(id)
	}
	if h.dynamicSearch != nil {
		if session := h.dynamicSearch.sessions[id]; session != nil && session.session != nil {
			done = append(done, session.session.Done())
		}
		h.dynamicSearch.ClosePlugin(id)
	}
	if h.noUIEntries != nil {
		for task := range h.noUIEntries.tasks {
			if task.record.Manifest.ID == id && task.session != nil {
				done = append(done, task.session.Done())
			}
		}
		h.noUIEntries.ClosePlugin(id)
	}

	return done
}

// openDynamicSession 读取固定版本并建立只启用动态搜索 Host 的隐藏会话。
func (h *launcherHost) openDynamicSession(ctx context.Context, id, transactionID string) (pluginSession, error) {
	if h.app.pluginSessions != nil {
		return h.app.pluginSessions(ctx, id, transactionID)
	}
	if h.installer == nil {
		return nil, errors.New("app: plugin installer unavailable")
	}
	granted, _ := ctx.Value(grantedCapabilitiesContextKey{}).([]string)

	return pluginruntime.New(ctx, h.installer, id, transactionID, pluginruntime.Options{
		ManifestBytes:       h.app.pluginInstall.Policy.ManifestBytes,
		BundleBytes:         h.app.pluginInstall.Policy.Limits.FileBytes,
		GrantedCapabilities: granted,
		Storage:             h.installer,
		DynamicSearch:       true,
	})
}

// openNoUISession 读取固定版本并为一次性无界面任务启用入口 Host。
func (h *launcherHost) openNoUISession(
	ctx context.Context,
	record catalog.Record,
	payload pluginEntryPayload,
	permissions pluginPermissionSnapshot,
) (pluginSession, error) {
	if h.app.pluginSessions != nil {
		return h.app.pluginSessions(ctx, record.Manifest.ID, record.TransactionID)
	}
	if h.installer == nil {
		return nil, errors.New("app: plugin installer unavailable")
	}

	return pluginruntime.New(ctx, h.installer, record.Manifest.ID, record.TransactionID, pluginruntime.Options{
		ManifestBytes:       h.app.pluginInstall.Policy.ManifestBytes,
		BundleBytes:         h.app.pluginInstall.Policy.Limits.FileBytes,
		GrantedCapabilities: permissions.granted,
		PendingCapabilities: permissions.pending,
		PolicyVersion:       permissions.policyVersion,
		ConfirmCapability:   h.confirmCapability,
		CapabilitiesChanged: h.capabilitiesChanged,
		Storage:             h.installer,
		EntryCode:           payload.code,
		EntryParams:         payload.params,
		EntryInput:          payload.input,
		RunWithoutUI:        true,
	})
}

// mountDynamicSession 把动态会话挂到隐藏、不占任务栏的窗口树；空闲释放时关闭窗口。
func (h *launcherHost) mountDynamicSession(session pluginSession) (*core.Window, error) {
	var mountErr error
	window := desktop.OpenWindow(h.cx, core.WindowOptions{
		Title: appName, Width: 1, Height: 1, Hidden: true, SkipTaskbar: true,
	}, func(view *core.Scope) core.Node {
		node, err := session.Mount(view)
		if err != nil {
			mountErr = err
			return nil
		}
		return node
	})
	if window == nil {
		if mountErr == nil {
			mountErr = errors.New("app: hidden window is unavailable")
		}
		return nil, mountErr
	}
	if mountErr != nil {
		window.Close()
		return nil, mountErr
	}

	return window, nil
}

// detach 把正在运行的插件原地转为独立窗口；下次唤起再创建新的启动器。
func (h *launcherHost) detach(inst *launcherInstance) {
	if inst == nil || inst.panel == nil || inst.panel.Detached() || !inst.runner.CanDetach() {
		return
	}
	inst.panel.detachChrome(inst.runner.Title())
	// 独立插件窗口使用自己的任务栏身份与图标，避免与宿主或其它插件合并。
	pluginID := inst.runner.CurrentID()
	applyPluginTaskbarIdentity(inst.panel, pluginID, h.log, h.pluginIconLoader(pluginID))
	inst.runner.stopRecovery()
	if h.current == inst {
		h.dynamicSearch.SetQuery("")
		h.setClipboardContext(launcherClipboard{})
		h.current = nil
	}
}

// trackSettings 登记唯一设置实例；旧窗口只能结束自己仍拥有的登记和预览。
func (h *launcherHost) trackSettings(previous, next *settingsSession) bool {
	if previous != nil && h.settingsSession != previous {
		return false
	}
	h.settingsSession = next
	return true
}

// remove 在窗口销毁后移除实例；当前启动器关闭时等待下次按需创建。
func (h *launcherHost) remove(inst *launcherInstance) {
	h.live = slices.DeleteFunc(h.live, func(current *launcherInstance) bool {
		return current == inst
	})
	if h.current == inst {
		h.dynamicSearch.SetQuery("")
		h.setClipboardContext(launcherClipboard{})
		h.current = nil
	}
}

// refreshClipboard 重新读取剪贴板，并更新内容匹配入口。
//
// 与 ZTools 一致：唤起时只带入最近 autoPaste 窗口内复制的内容；窗口为 0
// 时不自动带入。文本只在没有图片/文件时作为 over 匹配上下文，不写入查询词。
func (h *launcherHost) refreshClipboard() {
	if h == nil || h.cx == nil || h.clipboard == nil || h.cx.Disposed() {
		return
	}
	window := time.Duration(0)
	if h.autoPaste != nil {
		window = h.autoPaste()
	}
	if window <= 0 {
		h.setClipboardContext(launcherClipboard{})
		return
	}
	h.setClipboardContext(launcherClipboard{})
	ctx := h.beginClipboardRequest()
	h.cx.ClipboardChangeCount(func(count int64) {
		if ctx.Err() != nil {
			return
		}
		h.observeClipboardChangeCount(count)
		if h.lastClipboardChange.IsZero() || time.Since(h.lastClipboardChange) > window {
			h.setClipboardContext(launcherClipboard{})
			return
		}
		h.clipboard.Set(&launcherClipboard{Pending: true})
		h.readClipboardContext(ctx)
	})
}

func (h *launcherHost) readClipboardContext(ctx context.Context) {
	h.cx.ReadClipboardFiles(func(uris []string) {
		if ctx.Err() != nil {
			return
		}
		if len(uris) != 0 {
			h.readClipboardFiles(ctx, uris)
			return
		}
		h.cx.ReadClipboardImage(func(img core.ClipboardImage, ok bool, err error) {
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				h.setClipboardContext(launcherClipboard{})
				return
			}
			if ok {
				h.readClipboardImage(ctx, img.PNG)
				return
			}
			h.cx.ReadClipboard(func(text string) {
				if ctx.Err() == nil {
					h.setClipboardContext(launcherClipboard{Text: text})
				}
			})
		})
	})
}

// watchClipboard 每秒轮询剪贴板序列号，记录最近一次复制的时间。
//
// NSGo 0.5.0 没有剪贴板变更订阅，只能轮询；计数相同表示内容未变。启动时先
// 建立基线，后续每秒检查一次；窗口显示时也会主动读取计数以降低轮询竞态。轮询归
// 应用根作用域，退出时随 owner 停止。序列号不可用时不清空已有时间。
func (h *launcherHost) watchClipboard() {
	if h == nil || h.cx == nil {
		return
	}
	cx := h.cx
	var tick func()
	tick = func() {
		cx.ClipboardChangeCount(func(count int64) {
			if cx.Disposed() {
				return
			}
			h.observeClipboardChangeCount(count)
			cx.AfterFunc(time.Second, tick)
		})
	}
	tick()
}

func (h *launcherHost) observeClipboardChangeCount(count int64) {
	if count < 0 {
		return
	}
	if h.clipboardCountKnown && count != h.clipboardChangeCount {
		h.lastClipboardChange = time.Now()
	}
	h.clipboardChangeCount = count
	h.clipboardCountKnown = true
}

// setClipboardContext 发布新快照并取消上一轮读取。
func (h *launcherHost) setClipboardContext(snapshot launcherClipboard) {
	if h.cancelClipboard != nil {
		h.cancelClipboard()
		h.cancelClipboard = nil
	}
	h.clipboard.Set(&snapshot)
}

// matchClipboardEntries 仅在有内容时订阅安装记录，让禁用、更新和卸载及时移除旧入口。
func (h *launcherHost) matchClipboardEntries() []search.Entry {
	snapshot := h.clipboard.Get()
	if !snapshot.hasContent() || h.settings.Plugins.State == nil {
		return nil
	}
	records := h.settings.Plugins.State().Records
	entries := make([]search.Entry, 0)
	files := fileInfos(snapshot.Files)
	for _, record := range records {
		if !record.Enabled {
			continue
		}
		for _, feature := range record.Manifest.Entries {
			if record.Manifest.IsDataMigrationEntry(feature.Code) {
				continue
			}
			if feature.MainPush {
				continue
			}
			if !feature.MatchesImage(len(snapshot.ImagePNG) > 0) &&
				!feature.MatchesFiles(files) &&
				!feature.MatchesText(snapshot.Text) &&
				!feature.MatchesRegex(snapshot.Text) {
				continue
			}
			keywords := slices.Clone(feature.Keywords)
			keywords = append(keywords, record.Manifest.Name, record.Manifest.ID)
			entries = append(entries, search.Entry{
				ID:           pluginEntryID(record.Manifest.ID, feature.Code),
				Title:        feature.Title,
				Kind:         search.Plugin,
				Icon:         "apps",
				Keywords:     keywords,
				Singleton:    record.Manifest.Singleton,
				RunWithoutUI: feature.Mode == manifest.EntryModeNone,
				Input: &search.Input{
					Text:     snapshot.Text,
					ImagePNG: snapshot.ImagePNG,
					Files:    snapshot.Files,
				},
			})
		}
	}
	return entries
}

// queryEntries 返回 over/regex 入口按当前查询文本匹配的结果。
//
// 有剪贴板文字、图片或文件时优先使用剪贴板上下文：ZTools 的规则同样以
// 粘贴内容代替查询词，避免同一入口因两种文本来源重复出现在结果中。
func (h *launcherHost) queryEntries(query string) []search.Entry {
	if h == nil || strings.TrimSpace(query) == "" {
		return nil
	}
	if h.clipboard != nil && h.clipboard.Get().active() {
		return nil
	}
	var records []catalog.Record
	if h.settings.Plugins.State != nil {
		records = h.settings.Plugins.State().Records
	}
	entries := make([]search.Entry, 0)
	for _, record := range records {
		if !record.Enabled {
			continue
		}
		for _, feature := range record.Manifest.Entries {
			if record.Manifest.IsDataMigrationEntry(feature.Code) {
				continue
			}
			if feature.MainPush || (!feature.MatchesText(query) && !feature.MatchesRegex(query)) {
				continue
			}
			keywords := slices.Clone(feature.Keywords)
			keywords = append(keywords, record.Manifest.Name, record.Manifest.ID)
			entries = append(entries, search.Entry{
				ID:           pluginEntryID(record.Manifest.ID, feature.Code),
				Title:        feature.Title,
				Kind:         search.Plugin,
				Icon:         "apps",
				Keywords:     keywords,
				Singleton:    record.Manifest.Singleton,
				RunWithoutUI: feature.Mode == manifest.EntryModeNone,
				Input:        &search.Input{Text: query},
			})
		}
	}

	return entries
}

// fileInfos 把剪贴板文件转换为清单匹配所需的最小结构。
func fileInfos(files []search.InputFile) []manifest.FileInfo {
	infos := make([]manifest.FileInfo, len(files))
	for i, file := range files {
		infos[i] = manifest.FileInfo{Name: file.Name, IsDirectory: file.Directory}
	}
	return infos
}

func (snapshot *launcherClipboard) active() bool {
	return snapshot.Pending || snapshot.hasContent()
}

func (snapshot *launcherClipboard) hasContent() bool {
	return len(snapshot.ImagePNG) > 0 || len(snapshot.Files) > 0 || strings.TrimSpace(snapshot.Text) != ""
}

// clipboardPreview 返回搜索栏展示所需的剪贴板内容；无内容时为 nil。
func (h *launcherHost) clipboardPreview() *search.Input {
	if h == nil || h.clipboard == nil {
		return nil
	}
	snapshot := h.clipboard.Get()
	if !snapshot.hasContent() {
		return nil
	}
	return &search.Input{Text: snapshot.Text, ImagePNG: snapshot.ImagePNG, Files: snapshot.Files}
}

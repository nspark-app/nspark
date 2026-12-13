package app

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

const (
	// pluginOpenTimeout 限制一次已安装入口的读取与沙箱创建，超时后不展示半启动内容。
	pluginOpenTimeout = 10 * time.Second
	// pluginBodyHeight 给内嵌正文一个确定高度；FitContent 面板不会从 flex/滚动
	// 根节点推导尺寸，未限高时插件正文会收缩为零高。
	pluginBodyHeight = launcher.PanelMaxHeight - launcher.HeaderHeight

	// 以下固定文案不包含脚本错误文本、插件路径或运行时细节；错误码用于诊断
	// 反馈与支持定位，保持稳定且不含本地信息。
	pluginMessageLoading    = "正在启动插件…"
	pluginMessageOpenFailed = "插件启动失败，请返回搜索重试。(NSP-PLUGIN-001)"
	pluginMessageTimeout    = "插件启动超时，已结束。(NSP-PLUGIN-002)"
	pluginMessageCrashed    = "插件运行出错，已结束。(NSP-PLUGIN-003)"
	pluginMessageStopped    = "插件已结束运行。"
)

// pluginPhase 是宿主侧的内嵌正文状态，不向插件或搜索暴露。
type pluginPhase uint8

const (
	pluginPhaseIdle pluginPhase = iota
	pluginPhaseLoading
	pluginPhaseRunning
	pluginPhaseFailed
	pluginPhaseStopped
)

// pluginSession 只暴露宿主正文挂载、关闭与诊断所需的会话能力。
// 真实会话由 runtime.Session 提供；测试可以注入不执行代码的假实现。
type pluginSession interface {
	Mount(*core.Scope) (core.Node, error)
	Close()
	Done() <-chan struct{}
	State() pluginruntime.State
}

// grantedCapabilitiesContextKey 把本次启动的授予集从图线程传给后台会话构造，
// 不修改 opener 签名，也不把授予状态放进插件清单或搜索条目。
type grantedCapabilitiesContextKey struct{}

type pendingCapabilitiesContextKey struct{}

type capabilityPolicyVersionContextKey struct{}

// entryCodeContextKey 把本次打开的多入口 code 传给后台会话构造。
type entryCodeContextKey struct{}

// entryParamsContextKey 把所选入口的静态参数传给后台会话构造。
type entryParamsContextKey struct{}

// entryInputContextKey 把剪贴板内容匹配的最小输入传给后台会话构造。
type entryInputContextKey struct{}

// pluginSessionOpener 在后台读取固定已安装版本并建立会话。
// 实现必须在返回后继续遵守 ctx 的取消，调用方不会在成功时立即取消它。
type pluginSessionOpener func(ctx context.Context, id, transactionID string) (pluginSession, error)

// pluginRunnerOptions 组装内嵌会话所需的应用依赖。
// Recovery 在每次隐藏时读取当前恢复期；nil 使用默认 5 分钟，0 表示立即关闭。
type pluginRunnerOptions struct {
	Open     pluginSessionOpener
	Lookup   func(id string) (catalog.Record, bool)
	Mode     *core.Signal[string]
	Brand    *core.SVG
	Log      *slog.Logger
	Recovery func() time.Duration
	// Visible 返回主面板真实可见状态；nil 时在 Bind 后读取宿主窗口。
	Visible func() bool
	// OnError 在插件进入失败状态时收到固定错误文案（含稳定错误码），供宿主
	// 记录最近一次错误并在诊断信息中展示；不包含脚本原文或本地路径。
	OnError func(string)
	// Permissions 在图线程返回已授权、待确认能力及策略版本；nil 时沿用全部声明。
	Permissions func(id string, declared []string) pluginPermissionSnapshot
	// Update 返回当前插件在市场中的更高版本；nil 或 false 时不显示更新入口。
	Update func(id string) (market.Entry, bool)
	// OpenUpdate 打开独立设置中的市场；InstallUpdate 只开始下载/预览，仍需确认安装。
	OpenUpdate    func()
	InstallUpdate func(market.Entry)
	UpdateAllowed func(market.Entry) bool
}

// pluginRunner 管理主面板内唯一的内嵌插件会话。
//
// 所有公开方法只在图线程调用；后台只负责读取与创建会话，并通过 Scope.Post
// 交回结果。代次令牌丢弃晚到的完成，隐藏期限使用图定时器，不轮询可见性。
type pluginRunner struct {
	cx            *core.Scope
	open          pluginSessionOpener
	lookup        func(string) (catalog.Record, bool)
	mode          *core.Signal[string]
	brand         *core.SVG
	log           *slog.Logger
	recovery      func() time.Duration
	visible       func() bool
	update        func(id string) (market.Entry, bool)
	openUpdate    func()
	installUpdate func(market.Entry)
	updateAllowed func(market.Entry) bool
	onError       func(string)
	permissions   func(string, []string) pluginPermissionSnapshot

	phase   *core.Signal[pluginPhase]
	title   *core.Signal[string]
	message *core.Signal[string]

	view *core.Scope
	// 以下字段只在图线程读写。
	// detached 返回当前窗口是否已分离；closeWindow 结束独立窗口；detach 请求原地分离。
	detached    func() bool
	closeWindow func()
	detach      func()
	generation  uint64
	currentID   string
	// currentEntry 记录本次打开的清单入口 code；入口参数与动态选择经 EntryInput 传递。
	currentEntry string
	pendingEntry *pluginEntryPayload
	// 加载期间已经固定授权，直到真实会话挂载前用它判断待重启状态。
	openingGrants []string
	session       pluginSession
	node          core.Node
	// 搜索与插件正文归本次运行的稳定作用域，原地分离只重新放置标题栏。
	searchOwner     *core.Scope
	titleSearch     *titlesearch.Search
	cancel          context.CancelFunc
	openStop        func() bool
	recoverStop     func() bool
	visibilityKnown bool
	lastVisible     bool
}

// newPluginRunner 创建会话状态；构造阶段不读取安装目录，也不挂载正文。
func newPluginRunner(cx *core.Scope, options pluginRunnerOptions) *pluginRunner {
	return &pluginRunner{
		cx: cx, open: options.Open, lookup: options.Lookup, mode: options.Mode,
		brand: options.Brand, log: options.Log, recovery: options.Recovery, visible: options.Visible,
		update: options.Update, openUpdate: options.OpenUpdate,
		installUpdate: options.InstallUpdate, updateAllowed: options.UpdateAllowed,
		onError: options.OnError, permissions: options.Permissions,
		phase:   core.NewSignal(cx, pluginPhaseIdle),
		title:   core.NewSignal(cx, ""),
		message: core.NewSignal(cx, ""),
	}
}

// fail 发布固定错误文案，并把最近一次错误交给宿主诊断记录。
func (r *pluginRunner) fail(message string) {
	r.message.Set(message)
	if r.onError != nil {
		r.onError(message)
	}
}

// Bind 绑定主面板视图作用域，并开始跟踪宿主窗口的隐藏与恢复。
// 必须在图线程调用一次；应用退出、视图销毁时 effect 与期限一并停止。
func (r *pluginRunner) Bind(view *core.Scope) {
	if r == nil || view == nil || r.view != nil || view.Disposed() {
		return
	}
	r.view = view
	if r.visible == nil {
		window := desktop.CurrentWindow(view)
		r.visible = window.Visible
	}
	visible := r.visible
	// Bind 可由另一窗口的按钮调用；Effect 必须归属本窗口，而不是短命的按钮 owner。
	view.Run(func() {
		view.Effect(func() {
			current := visible()
			if !r.visibilityKnown {
				r.visibilityKnown = true
				r.lastVisible = current
				return
			}
			if current == r.lastVisible {
				return
			}
			r.lastVisible = current
			if current {
				r.stopRecovery()
				return
			}
			r.hidden()
		})
	})
}

// BindChrome 绑定窗口分离状态与关闭入口；由宿主编排器在窗口创建后调用一次。
func (r *pluginRunner) BindChrome(detached func() bool, closeWindow func(), detach func()) {
	if r == nil {
		return
	}
	r.detached = detached
	r.closeWindow = closeWindow
	r.detach = detach
}

// detachedNow 返回窗口是否已分离；查询本身不建立渲染依赖，避免正文重建。
func (r *pluginRunner) detachedNow() bool {
	return r != nil && r.detached != nil && core.Untracked(r.cx, r.detached)
}

// bodyStyle 让正文在启动器内保持固定高度，分离后填满独立窗口。
// 由 View.StyleFunc 在渲染作用域调用，只更新样式而不重挂插件控件。
func (r *pluginRunner) bodyStyle() core.Style {
	if r.detached != nil && r.detached() {
		return core.Style{FlexGrow: 1}
	}
	size := launcher.ContentSizeWithinWorkArea(r.view, core.Size{
		Width: launcher.PanelWidth, Height: launcher.PanelMaxHeight,
	})
	return core.Style{Height: core.Pt(max(1, size.Height-launcher.HeaderHeight))}
}

// Title 返回当前插件标题；没有会话时为空。
func (r *pluginRunner) Title() string {
	if r == nil {
		return ""
	}
	return r.title.GetUntracked()
}

// CanDetach 只允许正在启动或运行的会话原地分离。
func (r *pluginRunner) CanDetach() bool {
	if r == nil || r.detachedNow() || r.detach == nil {
		return false
	}
	switch r.phase.GetUntracked() {
	case pluginPhaseLoading, pluginPhaseRunning:
		return true
	default:
		return false
	}
}

// exitOrClose 在嵌入式正文中返回搜索，在独立窗口中结束该窗口。
func (r *pluginRunner) exitOrClose() {
	if r.detachedNow() {
		if r.closeWindow != nil {
			r.closeWindow()
		}
		return
	}
	r.Exit()
}

// CurrentID 返回当前加载/运行的插件 ID；没有会话时为空。仅图线程调用。
func (r *pluginRunner) CurrentID() string {
	if r == nil {
		return ""
	}
	return r.currentID
}

// RunsPlugin 报告当前是否正在加载或运行指定插件；供显式单例复用判断。
// 失败或已结束的会话不算可复用实例。
func (r *pluginRunner) RunsPlugin(id string) bool {
	if r == nil || id == "" || r.currentID != id {
		return false
	}
	switch r.phase.GetUntracked() {
	case pluginPhaseLoading, pluginPhaseRunning:
		return true
	default:
		return false
	}
}

type pluginEntryPayload struct {
	code         string
	params       map[string]string
	input        *pluginruntime.EntryInput
	runWithoutUI bool
}

func pluginEntryData(record catalog.Record, entry search.Entry) (pluginEntryPayload, error) {
	id, code := splitPluginEntryID(entry.ID)
	if id != record.Manifest.ID {
		return pluginEntryPayload{}, errPluginNotRunnable
	}
	var params map[string]string
	var runWithoutUI bool
	if code != "" {
		if record.Manifest.IsDataMigrationEntry(code) {
			return pluginEntryPayload{}, errPluginNotRunnable
		}
		found := false
		for _, feature := range record.Manifest.Entries {
			if feature.Code == code {
				params = maps.Clone(feature.Params)
				runWithoutUI = feature.Mode == manifest.EntryModeNone
				found = true
				break
			}
		}
		if !found {
			return pluginEntryPayload{}, errPluginNotRunnable
		}
	}
	if entry.RunWithoutUI != runWithoutUI {
		return pluginEntryPayload{}, errPluginNotRunnable
	}
	payload := pluginEntryPayload{code: code, params: params, runWithoutUI: runWithoutUI}
	if entry.Input != nil {
		files := make([]pluginruntime.EntryInputFile, len(entry.Input.Files))
		for index, file := range entry.Input.Files {
			files[index] = pluginruntime.EntryInputFile{Name: file.Name, Path: file.Path, Directory: file.Directory}
		}
		var dynamic *pluginruntime.DynamicSelection
		if selection := entry.Input.Dynamic; selection != nil {
			dynamic = &pluginruntime.DynamicSelection{
				RequestID: selection.RequestID, ItemID: selection.ItemID,
				Title: selection.Title, Subtitle: selection.Subtitle,
			}
		}
		payload.input = &pluginruntime.EntryInput{
			Text: entry.Input.Text, ImagePNG: slices.Clone(entry.Input.ImagePNG),
			Files: files, Dynamic: dynamic,
		}
	}

	return payload, nil
}

// UpdateEntry 把新的单例入口参数交给已有会话，不关闭或重建插件运行时。
func (r *pluginRunner) UpdateEntry(entry search.Entry) error {
	if r == nil {
		return errPluginNotRunnable
	}
	id, _ := splitPluginEntryID(entry.ID)
	if !r.RunsPlugin(id) {
		return errPluginNotRunnable
	}
	record, ok := r.lookup(id)
	if !ok || !record.Enabled || !record.Manifest.Singleton {
		return errPluginNotRunnable
	}
	payload, err := pluginEntryData(record, entry)
	if err != nil {
		return err
	}
	if payload.runWithoutUI {
		return errPluginNoUIUnavailable
	}
	if r.session == nil {
		if r.phase.GetUntracked() != pluginPhaseLoading {
			return pluginruntime.ErrEntryUpdateUnavailable
		}
		r.pendingEntry = &payload
		r.currentEntry = payload.code

		return nil
	}
	updater, ok := r.session.(interface {
		UpdateEntry(string, map[string]string, *pluginruntime.EntryInput) error
	})
	if !ok {
		return pluginruntime.ErrEntryUpdateUnavailable
	}
	if err := updater.UpdateEntry(payload.code, payload.params, payload.input); err != nil {
		return err
	}
	r.currentEntry = payload.code

	return nil
}

// Open 关闭现有会话并启动条目对应的固定版本；读取在后台完成，不阻塞图线程。
func (r *pluginRunner) Open(entry search.Entry) error {
	if r == nil || r.open == nil || r.view == nil || r.view.Disposed() {
		return errPluginNotRunnable
	}
	id, _ := splitPluginEntryID(entry.ID)
	if id == "" || id == entry.ID {
		return errors.New("app: unknown plugin entry")
	}
	record, ok := r.lookup(id)
	if !ok || !record.Enabled {
		return errPluginNotRunnable
	}
	payload, err := pluginEntryData(record, entry)
	if err != nil {
		return err
	}
	if payload.runWithoutUI {
		return errPluginNoUIUnavailable
	}
	permissions := pluginPermissionSnapshot{granted: slices.Clone(record.Manifest.Capabilities)}
	if r.permissions != nil {
		permissions = r.permissions(id, record.Manifest.Capabilities)
	}
	permissions.granted = slices.Clone(permissions.granted)
	if permissions.granted == nil {
		permissions.granted = []string{}
	}
	permissions.pending = slices.Clone(permissions.pending)
	if permissions.pending == nil {
		permissions.pending = []string{}
	}

	// 打开入口来自搜索结果项的事件所有者；切换到运行器自己的宿主 scope，
	// 使生命周期 context 和加载期限归属应用级 owner，不随结果列表重建被取消。
	r.cx.Run(func() {
		r.cx.Batch(func() {
			r.invalidate()
			r.generation++
			generation := r.generation
			r.currentID = id
			r.openingGrants = permissions.granted
			r.currentEntry = payload.code
			r.pendingEntry = nil
			r.view.Run(func() {
				r.searchOwner = r.view.Child()
				r.titleSearch = titlesearch.New(r.searchOwner)
			})
			cancelCtx, cancel := context.WithCancel(r.cx.Context())
			ctx := context.WithValue(cancelCtx, grantedCapabilitiesContextKey{}, permissions.granted)
			ctx = context.WithValue(ctx, pendingCapabilitiesContextKey{}, permissions.pending)
			ctx = context.WithValue(ctx, capabilityPolicyVersionContextKey{}, permissions.policyVersion)
			ctx = context.WithValue(ctx, entryCodeContextKey{}, payload.code)
			ctx = context.WithValue(ctx, entryParamsContextKey{}, payload.params)
			ctx = context.WithValue(ctx, entryInputContextKey{}, payload.input)
			r.cancel = cancel
			r.title.Set(record.Manifest.Name)
			r.message.Set("")
			r.phase.Set(pluginPhaseLoading)
			r.mode.Set(panelModePlugin)
			r.openStop = r.cx.AfterFunc(pluginOpenTimeout, func() {
				if r.generation != generation || r.phase.GetUntracked() != pluginPhaseLoading {
					return
				}
				r.cx.Batch(func() {
					r.invalidate()
					r.phase.Set(pluginPhaseFailed)
					r.fail(pluginMessageTimeout)
				})
			})
			go func() {
				session, err := r.open(ctx, id, record.TransactionID)
				r.cx.Post(func() { r.opened(generation, session, err) })
			}()
		})
	})

	return nil
}

// opened 在图线程接住后台读取结果；过期代次的会话立即释放，不进入正文。
func (r *pluginRunner) opened(generation uint64, session pluginSession, err error) {
	if generation != r.generation {
		if session != nil {
			session.Close()
		}
		return
	}
	if r.openStop != nil {
		r.openStop()
		r.openStop = nil
	}
	if err != nil || session == nil {
		if session != nil {
			session.Close()
		}
		r.cx.Batch(func() {
			r.invalidate()
			r.phase.Set(pluginPhaseFailed)
			r.fail(pluginMessageOpenFailed)
		})
		return
	}

	// 可选接口让旧假会话维持原有测试合同；真实运行时始终绑定独立搜索桥。
	if binder, ok := session.(interface {
		BindTitleSearch(*titlesearch.Search) error
	}); ok {
		if bindErr := binder.BindTitleSearch(r.titleSearch); bindErr != nil {
			session.Close()
			r.invalidate()
			r.phase.Set(pluginPhaseFailed)
			r.fail(pluginMessageOpenFailed)
			return
		}
	}
	if r.pendingEntry != nil {
		updater, ok := session.(interface {
			UpdateEntry(string, map[string]string, *pluginruntime.EntryInput) error
		})
		if !ok || updater.UpdateEntry(r.pendingEntry.code, r.pendingEntry.params, r.pendingEntry.input) != nil {
			r.pendingEntry = nil
			session.Close()
			r.invalidate()
			r.phase.Set(pluginPhaseFailed)
			r.fail(pluginMessageOpenFailed)
			return
		}
		r.pendingEntry = nil
	}
	// 异步读取期间面板可能已隐藏，正文首次渲染即采用当前调度状态。
	if r.recoverStop != nil {
		setEmbeddedHidden(session, true)
	}
	node, mountErr := session.Mount(r.searchOwner)
	if mountErr != nil {
		session.Close()
		r.cx.Batch(func() {
			r.invalidate()
			r.phase.Set(pluginPhaseFailed)
			r.fail(pluginMessageOpenFailed)
		})
		return
	}
	r.session = session
	r.node = node
	r.phase.Set(pluginPhaseRunning)
	// 插件会话自行结束（脚本错误或内部关闭）时只更新宿主正文，不终止启动器。
	go func() {
		<-session.Done()
		r.cx.Post(func() { r.sessionClosed(generation, session) })
	}()
	// tsx 会 Confine 插件作用域，插件自身不能抢焦点；宿主在正文布局后交接焦点。
	r.cx.RequestAnimationFrame(func(time.Time) {
		if generation != r.generation || r.phase.GetUntracked() != pluginPhaseRunning ||
			r.view == nil || r.view.Disposed() {
			return
		}
		core.MoveFocus(r.view, core.FocusDirNext, false)
	})
}

// sessionClosed 收敛插件内部结束；状态错误只用于区分固定文案，不展示原文。
func (r *pluginRunner) sessionClosed(generation uint64, session pluginSession) {
	if generation != r.generation || r.session != session {
		return
	}
	state := session.State()
	r.session = nil
	r.node = nil
	r.releaseTitleSearch()
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	if state.Err != nil {
		r.phase.Set(pluginPhaseFailed)
		r.fail(pluginMessageCrashed)
	} else {
		r.phase.Set(pluginPhaseStopped)
		r.message.Set(pluginMessageStopped)
	}
	// 隐藏期间崩溃或结束时没有可恢复会话，按失败提示的隐藏规则立即回到搜索。
	if !r.lastVisible {
		r.hidden()
	}
}

// CloseID 在卸载移除文件前关闭匹配插件的会话；独立窗口一并关闭。
func (r *pluginRunner) CloseID(id string) {
	if r == nil || id == "" || r.currentID != id {
		return
	}
	r.exitOrClose()
}

// Exit 关闭当前内嵌会话并回到搜索模式；独立窗口必须由 exitOrClose 关闭外壳。
func (r *pluginRunner) Exit() {
	if r == nil {
		return
	}
	r.cx.Batch(func() {
		r.invalidate()
		r.phase.Set(pluginPhaseIdle)
		r.title.Set("")
		r.message.Set("")
		r.mode.Set(panelModeLauncher)
	})
}

// Close 在应用退出时释放会话与在途读取，不改变窗口或模式。
func (r *pluginRunner) Close() {
	if r == nil {
		return
	}
	r.cx.Batch(func() {
		r.invalidate()
		r.phase.Set(pluginPhaseIdle)
		r.title.Set("")
		r.message.Set("")
	})
}

// invalidate 使在途完成失效并释放当前会话；只由图线程调用。
func (r *pluginRunner) invalidate() {
	r.generation++
	r.currentID = ""
	r.openingGrants = nil
	r.pendingEntry = nil
	if r.openStop != nil {
		r.openStop()
		r.openStop = nil
	}
	r.stopRecovery()
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
	}
	if r.session != nil {
		session := r.session
		r.session = nil
		session.Close()
	}
	r.node = nil
	r.releaseTitleSearch()
}

// releaseTitleSearch 只释放本次运行的标题栏与正文 owner，不影响其他窗口或新实例。
func (r *pluginRunner) releaseTitleSearch() {
	if r.titleSearch != nil {
		r.titleSearch.Close()
		r.titleSearch = nil
	}
	if r.searchOwner != nil {
		r.searchOwner.Dispose()
		r.searchOwner = nil
	}
}

// hidden 在窗口隐藏后启动恢复期；失败/结束提示没有会话，直接回到搜索。
func (r *pluginRunner) hidden() {
	// 独立窗口隐藏或最小化不属于启动器的失焦恢复期，不关闭它或切回搜索。
	if r.detachedNow() {
		r.stopRecovery()
		return
	}
	if r.phase.GetUntracked() == pluginPhaseIdle || r.mode.GetUntracked() != panelModePlugin {
		return
	}
	if r.session == nil && r.phase.GetUntracked() != pluginPhaseLoading {
		r.Exit()
		return
	}
	// 每个隐藏时刻读取最新配置；修改设置只影响之后的隐藏，不重排已启动的期限。
	recovery := settingsview.DefaultPluginRecovery
	if r.recovery != nil {
		// 不订阅配置：可见性 Effect 重跑会先销毁其定时器，导致当前恢复期限丢失。
		recovery = max(core.Untracked(r.cx, r.recovery), 0)
	}
	if recovery <= 0 {
		r.Exit()
		return
	}
	if r.recoverStop != nil {
		return
	}
	setEmbeddedHidden(r.session, true)
	r.recoverStop = r.cx.AfterFunc(recovery, func() {
		r.recoverStop = nil
		if r.detachedNow() || r.mode.GetUntracked() != panelModePlugin || r.lastVisible {
			return
		}
		r.Exit()
	})
}

// 一次性任务与动态搜索共用 pluginSession 接口，只有内嵌正文参与恢复期调度。
func setEmbeddedHidden(session pluginSession, hidden bool) {
	if embedded, ok := session.(interface{ SetEmbeddedHidden(bool) }); ok {
		embedded.SetEmbeddedHidden(hidden)
	}
}

// stopRecovery 取消尚未到期的恢复期限；没有期限时不做任何事。
func (r *pluginRunner) stopRecovery() {
	if r.recoverStop != nil {
		r.recoverStop()
		r.recoverStop = nil
		setEmbeddedHidden(r.session, false)
	}
}

// Content 返回当前插件正文；idle 或缺失会话时返回 nil，由宿主保持搜索模式。
// 分离后正文仍沿用同一节点，只把固定高度换成填满独立窗口。
func (r *pluginRunner) Content() *launcher.Content {
	if r == nil {
		return nil
	}
	switch r.phase.Get() {
	case pluginPhaseLoading:
		content := &launcher.Content{
			Title: r.title.Get(), Body: r.notice("plugin-runtime-loading", pluginMessageLoading, false),
			Back: r.exitOrClose, End: r.exitOrClose, FocusBack: true,
			Actions: r.headerActions(false), DetachedActions: r.headerActions(true),
		}
		if r.CanDetach() {
			content.Detach = r.detach
		}
		return content
	case pluginPhaseRunning:
		if r.node == nil {
			return nil
		}
		content := &launcher.Content{
			Title: r.title.Get(),
			Body: core.View{
				StyleFunc: r.bodyStyle,
				Children:  []core.Node{r.node},
			},
			Back: r.exitOrClose, End: r.exitOrClose, FocusBack: false,
			Center:  r.titleSearchNode(),
			Actions: r.headerActions(false), DetachedActions: r.headerActions(true),
		}
		if r.CanDetach() {
			content.Detach = r.detach
		}
		return content
	case pluginPhaseFailed, pluginPhaseStopped:
		alert := r.phase.Get() == pluginPhaseFailed
		return &launcher.Content{
			Title: r.title.Get(), Body: r.notice("plugin-runtime-error", r.message.Get(), alert),
			Back: r.exitOrClose, End: r.exitOrClose, FocusBack: true,
			Actions: r.headerActions(false), DetachedActions: r.headerActions(true),
		}
	default:
		return nil
	}
}

// titleSearchNode 在运行作用域创建输入 Holder；头栏切换形态不会销毁原生输入。
func (r *pluginRunner) titleSearchNode() core.Node {
	if r.titleSearch == nil || r.searchOwner == nil {
		return nil
	}
	return r.titleSearch.Node(r.searchOwner, titlesearch.NodeOptions{
		TestID: "plugin-title-search", Label: "搜索当前插件",
	})
}

// notice 是加载与结束状态的固定提示，不携带脚本错误或本地路径。
// 分离状态只由提示文本的局部绑定读取，不让正文建立重挂依赖。
func (r *pluginRunner) notice(testID, message string, alert bool) core.Node {
	role := core.RoleNone
	if alert {
		role = core.RoleAlert
	}
	return core.View{
		TestID: testID, Role: role,
		Style: core.Style{Direction: core.Column, Padding: core.All(32), Gap: 12},
		Children: []core.Node{
			core.Text{Content: message, Style: core.Style{FontSize: 14}},
			core.Text{
				TestID: "plugin-runtime-exit-hint",
				ContentFunc: func() string {
					if r.detached != nil && r.detached() {
						return "按 Esc 关闭窗口"
					}
					return "按 Esc 返回搜索"
				},
				Style: core.Style{FontSize: 12},
			},
		},
	}
}

// titlebarUpdateIcon 是标题栏更新入口的上箭头；不复制参考产品图标。
var titlebarUpdateIcon = core.MustParseSVG([]byte(`<svg viewBox="0 0 24 24" xmlns="http://www.w3.org/2000/svg" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"><path d="M12 19V5M5 12l7-7 7 7"/></svg>`))

// headerActions 组合可选的市场更新入口与原有品牌菜单；两者都没有时返回 nil。
func (r *pluginRunner) headerActions(detached bool) core.Node {
	children := []core.Node{}
	if update := r.updateAction(detached); update != nil {
		children = append(children, update)
	}
	if actions := r.actions(detached); actions != nil {
		children = append(children, actions)
	}
	if len(children) == 0 {
		return nil
	}

	return core.View{
		Style:    core.Style{Direction: core.Row, AlignItems: core.AlignCenter, ColumnGap: 4},
		Children: children,
	}
}

// updateAction 参考标题栏更新按钮组：悬停或键盘聚焦展开，点击图标也可展开。
// 仅点击明确动作才进入市场/下载预览，展开本身不结束或重建插件会话。
func (r *pluginRunner) updateAction(_ bool) core.Node {
	if r.update == nil || r.openUpdate == nil {
		return nil
	}
	return core.Func(func(cx *core.Scope) core.Node {
		opened := core.NewSignal(cx, false)
		entry := func() (market.Entry, bool) { return r.update(r.currentID) }
		allowed := func() bool {
			if r.installUpdate == nil || r.updateAllowed == nil {
				return false
			}
			incoming, ok := entry()
			return ok && r.updateAllowed(incoming)
		}
		actionStyle := launcher.TitlebarToolStyle(cx)
		actionStyle.Width = core.Pt(100)
		actionStyle.FontSize = 12
		return core.Show{When: func() bool { _, ok := entry(); return ok }, Then: func(*core.Scope) core.Node {
			return core.View{
				TestID:       "plugin-title-update-group",
				Desktop:      core.DesktopViewProps{WindowDrag: core.WindowDragOff},
				OnMouseEnter: func(core.MouseEvent) { opened.Set(true) },
				OnMouseLeave: func(core.MouseEvent) { opened.Set(false) },
				OnFocusIn:    func() { opened.Set(true) },
				OnFocusOut:   func() { opened.Set(false) },
				Style:        core.Style{Direction: core.Row, AlignItems: core.AlignCenter, FlexShrink: core.NoShrink},
				Children: []core.Node{
					core.View{StyleFunc: func() core.Style {
						if !opened.Get() {
							return core.Style{Display: core.DisplayNone}
						}
						return core.Style{Direction: core.Row, AlignItems: core.AlignCenter}
					}, Children: []core.Node{
						base.Button{TestID: "plugin-title-update-market", Label: "进入市场查看",
							Style: actionStyle, OnPress: func(core.PressEvent) { r.openUpdate() },
							Children: []core.Node{core.Text{Content: "进入市场查看", Style: core.Style{FontSize: 12}}}},
						base.Button{TestID: "plugin-title-update-install", Label: "立即升级",
							Hint:  "下载新版本后仍需确认安装，当前运行状态保持不变",
							Style: actionStyle, Disabled: func() bool { return !allowed() },
							OnPress: func(core.PressEvent) {
								if incoming, ok := entry(); ok && allowed() {
									r.installUpdate(incoming.Clone())
								}
							}, Children: []core.Node{core.Text{Content: "立即升级", Style: core.Style{FontSize: 12}}}},
					}},
					base.Button{TestID: "plugin-title-update", LabelFunc: func() string {
						incoming, _ := entry()
						return "有可用更新：" + incoming.Version
					}, Expanded: opened.Get, Style: launcher.TitlebarToolStyle(cx),
						// 原生点击先产生 MouseEnter，不能在 OnPress 再反转成关闭。
						OnPress: func(core.PressEvent) { opened.Set(true) },
						Children: []core.Node{core.Icon{SVG: titlebarUpdateIcon,
							Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}}},
				},
			}
		}}
	})
}

// actions 提供与设置正文一致的品牌与上下文菜单，只暴露结束运行。
func (r *pluginRunner) actions(detached bool) core.Node {
	if r.brand == nil {
		return nil
	}
	brand := r.brand

	return core.Dynamic(func(cx *core.Scope) core.Node {
		dark := cx.Env().Dark()
		text, background, border, hover := core.RGB(0x222222), core.RGB(0xFCFCFC), core.RGB(0xD6D6D6), core.RGB(0xEEEEEE)
		if dark {
			text, background, border, hover = core.RGB(0xF2F2F2), core.RGB(0x282828), core.RGB(0x484848), core.RGB(0x333333)
		}
		itemStyle := core.Style{
			Height: core.Pt(32), Direction: core.Row, AlignItems: core.AlignCenter,
			Padding: core.Symmetric(0, 12), CornerRadius: 4, FontSize: 13, Color: text,
			Hover: &core.Style{Background: hover}, Focus: &core.Style{Background: hover},
		}
		style := core.Style{Height: core.Pt(34), Direction: core.Row, AlignItems: core.AlignCenter,
			CornerRadius: 4, FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: text}}
		var trigger core.Node = core.View{
			Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, ColumnGap: 8},
			Children: []core.Node{
				core.Text{TestID: "plugin-panel-more", Content: "⋮", Style: core.Style{Color: text, FontSize: 22}},
				core.SVGView{TestID: "plugin-panel-icon", SVG: brand,
					Style: core.Style{Width: core.Pt(34), Height: core.Pt(34)}},
			},
		}
		if detached {
			style = launcher.TitlebarToolStyle(cx)
			trigger = core.Icon{TestID: "plugin-panel-more", SVG: launcher.TitlebarMoreIcon,
				Style: core.Style{Width: core.Pt(16), Height: core.Pt(16)}}
		}

		return core.View{
			Desktop: core.DesktopViewProps{WindowDrag: core.WindowDragOff},
			Children: []core.Node{base.Menu{
				TestID: "plugin-panel-actions", Label: "插件操作", Align: core.AlignEnd, Offset: 4,
				Style: style,
				PopupStyle: core.Style{Width: core.Pt(208), Background: background, BorderWidth: 1,
					BorderColor: border, CornerRadius: 6, Padding: core.All(4)},
				Trigger: trigger,
				Children: []core.Node{
					base.MenuItem{TestID: "plugin-action-exit", Style: itemStyle, OnSelect: r.exitOrClose,
						Children: []core.Node{core.Text{Content: "结束运行"},
							core.Text{Content: "Esc", Style: core.Style{Margin: core.Edges{Left: 16}, FontSize: 11}}}},
				},
			}},
		}
	})
}

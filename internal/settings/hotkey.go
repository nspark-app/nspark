package settings

import (
	"errors"
	"strconv"
	"strings"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
)

const (
	// DefaultHotkey 是产品已确认的默认全局呼出组合，不沿用参考软件的默认值。
	DefaultHotkey = "alt+space"

	// hotkeyStorageKey 属于应用私有 KV，恢复默认时删除该键。
	hotkeyStorageKey     = "launcher.hotkey"
	hotkeyInvalidMessage = "请使用修饰键组合或 F1–F24；Esc 用于取消录入"
)

var errInvalidHotkey = errors.New("settings: invalid launcher hotkey")

// NormalizeHotkey 校验单个 Windows 呼出组合，再由 NSGo 规范化修饰键顺序。
// 支持修饰键组合或单独功能键；不是结构体校验，也不预测系统实际注册结果。
func NormalizeHotkey(value string) (string, bool) {
	// 合法组合远短于此长度，先拒绝异常存储值，避免切分无界输入。
	if len(value) > 128 {
		return "", false
	}
	parts := strings.Split(strings.TrimSpace(value), "+")
	key := strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
	functionKey := hotkeyFunctionKey(key)
	if !functionKey && !hotkeyMainKey(key) {
		return "", false
	}
	if len(parts) == 1 && !functionKey {
		return "", false
	}

	event := core.KeyEvent{Key: key}
	for _, part := range parts[:len(parts)-1] {
		// 重复修饰键不能被 NSGo 的规范化去重掩盖，双击 Ctrl 也不属于此协议。
		switch strings.ToLower(strings.TrimSpace(part)) {
		case "ctrl":
			if event.Modifiers.Control {
				return "", false
			}
			event.Modifiers.Control = true
		case "alt":
			if event.Modifiers.Alt {
				return "", false
			}
			event.Modifiers.Alt = true
		case "shift":
			if event.Modifiers.Shift {
				return "", false
			}
			event.Modifiers.Shift = true
		case "meta":
			if event.Modifiers.Platform {
				return "", false
			}
			event.Modifiers.Platform = true
		default:
			return "", false
		}
	}
	return event.Shortcut(), true
}

// hotkeyFunctionKey 只接受 F1–F24 的规范名称；F12 等仍可能被操作系统拒绝。
func hotkeyFunctionKey(key string) bool {
	digits, ok := strings.CutPrefix(key, "f")
	if !ok {
		return false
	}
	number, err := strconv.Atoi(digits)
	return err == nil && number >= 1 && number <= 24 && strconv.Itoa(number) == digits
}

// hotkeyMainKey 的命名边界来自 NSGo 0.5.0 Windows 全局虚拟键表。
// Escape 留给取消录入；不接受 NSGo 不支持的 Insert、锁定键或裸修饰键。
func hotkeyMainKey(key string) bool {
	if len(key) == 1 {
		character := key[0]
		if character >= 'a' && character <= 'z' || character >= '0' && character <= '9' {
			return true
		}
	}
	switch key {
	case "backspace", "tab", "enter", "space", "pageup", "pagedown", "end", "home",
		"left", "up", "right", "down", "delete",
		";", "=", ",", "-", ".", "/", "`", "[", "\\", "]", "'", "plus", "minus":
		return true
	default:
		return false
	}
}

// ReadSavedHotkey 读取最后保存的合法组合；缺失、读失败或数据异常回到产品默认。
// 最近一次写失败不会抹掉可读的旧值，不能仅凭 Storage.Err 推断配置缺失。
func ReadSavedHotkey(cx *core.Scope) string {
	value, _ := cx.Storage().GetItem(hotkeyStorageKey)
	if key, ok := NormalizeHotkey(value); ok {
		return key
	}
	return DefaultHotkey
}

// SaveHotkey 将规范组合提交给应用私有 KV，失败保留旧值；默认值通过删除键表示。
// NSGo 的文件后端异步落盘，此接口接受写入不等于已验证同步持久化完成。
func SaveHotkey(cx *core.Scope, value string) error {
	key, ok := NormalizeHotkey(value)
	if !ok {
		return errInvalidHotkey
	}
	storage := cx.Storage()
	if key == DefaultHotkey {
		storage.RemoveItem(hotkeyStorageKey)
		return storage.Err()
	}
	if err := storage.SetItem(hotkeyStorageKey, key); err != nil {
		return err
	}
	return storage.Err()
}

// hotkeyRecorder 只拥有当前可见录入的局部状态，不拥有全局注册或保存值。
// 页面重建、隐藏或失焦时必须归还宿主提供的暂停令牌。
type hotkeyRecorder struct {
	scope     *core.Scope
	options   HotkeyOptions
	visible   func() bool
	ref       core.Ref
	recording *core.Signal[bool]
	preview   *core.Signal[string]
	problem   *core.Signal[string]
	release   func()
	stopFocus func()
	pending   string
	mainKey   string
	mainCode  string
}

// newHotkeyRecorder 绑定稳定页面 Scope；按键显示变化不重建录入节点或丢失焦点。
func newHotkeyRecorder(scope *core.Scope, options HotkeyOptions, visible func() bool) *hotkeyRecorder {
	r := &hotkeyRecorder{
		scope: scope, options: options, visible: visible,
		recording: core.NewSignal(scope, false),
		preview:   core.NewSignal(scope, ""),
		problem:   core.NewSignal(scope, ""),
	}
	scope.Cleanup(r.cancel)
	scope.OnBackPressWith(func() bool {
		if !r.recording.GetUntracked() {
			return false
		}
		r.cancel()
		return true
	}, core.BackOptions{Takes: r.recording.Get})
	scope.Effect(func() {
		visible := r.displayed()
		active := scope.Env().Lifecycle() == core.LifecycleActive
		if r.recording.Get() && (!visible || !active) {
			r.cancel()
		}
	})
	return r
}

// displayed 同时核对正文和窗口；Holder 保留 Scope 时由宿主报告正文已离开。
func (r *hotkeyRecorder) displayed() bool {
	window := desktop.CurrentWindow(r.scope)
	return (r.visible == nil || r.visible()) && (window == nil || window.Visible())
}

// available 只在宿主注入录入与提交动作后开放控件，不伪造未配置的功能。
func (r *hotkeyRecorder) available() bool {
	return r.options.Value != nil && r.options.Change != nil && r.options.BeginRecording != nil
}

// busy 是宿主变更事务状态；正在录入时不能因此禁用节点并丢失按键释放。
func (r *hotkeyRecorder) busy() bool {
	return r.options.Busy != nil && r.options.Busy()
}

// disabled 控制录入入口，录入中的按键仍由当前节点接收。
func (r *hotkeyRecorder) disabled() bool {
	return !r.available() || !r.recording.Get() && r.busy()
}

// menuDisabled 阻止提交事务或录入尚未结束时发起另一个预设请求。
func (r *hotkeyRecorder) menuDisabled() bool {
	return !r.available() || r.busy() || r.recording.Get()
}

// start 请求宿主暂停自己的呼出组合后才聚焦录入节点；拒绝时不进入录入状态。
func (r *hotkeyRecorder) start() {
	if r.disabled() || r.recording.GetUntracked() {
		return
	}
	release := r.options.BeginRecording()
	if release == nil {
		r.problem.Set("快捷键录入暂不可用，请稍后重试")
		return
	}
	r.release = release
	r.pending, r.mainKey, r.mainCode = "", "", ""
	r.preview.Set("")
	r.problem.Set("")
	r.recording.Set(true)
	r.ref.Focus()
	// 定时器归稳定正文 Scope，结束录入和正文销毁都会停止，不归 OnPress 的短命 owner。
	r.scope.Run(func() { r.stopFocus = watchHotkeyWindowKeyboard(r.scope, r.cancel) })
}

// cancel 先清除本地令牌再归还，重复失焦或清理不会重复恢复全局注册。
func (r *hotkeyRecorder) cancel() {
	if r.stopFocus != nil {
		r.stopFocus()
		r.stopFocus = nil
	}
	release := r.release
	r.release = nil
	r.pending, r.mainKey, r.mainCode = "", "", ""
	if !r.scope.Disposed() {
		r.recording.Set(false)
		r.preview.Set("")
	}
	if release != nil {
		release()
	}
}

// keyDown 消费录入期间的组合，避免 Ctrl+D、Ctrl+Q 等落到宿主动作。
// 仅暂存候选，主键仍按住时绝不调用全局注册或保存。
func (r *hotkeyRecorder) keyDown(event core.KeyEvent) bool {
	if !r.recording.GetUntracked() {
		if event.Shortcut() == "enter" || event.Shortcut() == "space" {
			r.start()
			return true
		}
		return false
	}
	if event.Key == "escape" {
		r.cancel()
		return true
	}
	if event.Key == "tab" && !event.Modifiers.Control && !event.Modifiers.Alt && !event.Modifiers.Platform {
		r.cancel()
		return false // Tab / Shift+Tab 取消录入后继续普通焦点导航。
	}
	if event.Repeat || r.pending != "" {
		return true
	}
	shortcut := event.Shortcut()
	if shortcut == "" {
		label := core.KeyLabel(core.KeyEvent{Key: "space", Modifiers: event.Modifiers}.Shortcut(), core.OSWindows, false)
		r.preview.Set(strings.TrimSuffix(strings.TrimSuffix(label, "Space"), "+"))
		return true
	}
	key, ok := NormalizeHotkey(shortcut)
	if !ok {
		r.problem.Set(hotkeyInvalidMessage)
		return true
	}
	r.pending, r.mainKey, r.mainCode = key, event.Key, event.Code
	r.preview.Set(core.KeyLabel(key, core.OSWindows, false))
	r.problem.Set("")
	return true
}

// keyUp 只在录入主键真实释放且窗口仍可见、活动、聚焦时提交候选。
// 先归还暂停令牌，再把请求交给宿主；当前显示值始终由宿主确认后发布。
func (r *hotkeyRecorder) keyUp(event core.KeyEvent) {
	if !r.recording.GetUntracked() || r.pending == "" || event.Key != r.mainKey {
		return
	}
	// 主 Enter 与小键盘 Enter 名称相同；候选有物理位置时只能由同一位置释放。
	// 未提供 Code 的后端退回 Key 名称，不能从修饰键是否仍按住推断释放来源。
	if r.mainCode != "" && event.Code != r.mainCode {
		return
	}
	visible := r.displayed()
	active := r.scope.Env().Lifecycle() == core.LifecycleActive
	if !visible || !active || !r.ref.HoldsFocus() || !hotkeyWindowHasKeyboard(r.scope) {
		r.cancel()
		return
	}
	key := r.pending
	r.cancel()
	r.options.Change(key)
}

// valueLabel 仅显示宿主保存值，不以尚未成功的录入候选替代配置。
func (r *hotkeyRecorder) valueLabel() string {
	key := DefaultHotkey
	if r.options.Value != nil {
		if value, ok := NormalizeHotkey(r.options.Value()); ok {
			key = value
		}
	}
	return core.KeyLabel(key, core.OSWindows, false)
}

// label 在录入时给出当前按键预览，结束后恢复由宿主拥有的值。
func (r *hotkeyRecorder) label() string {
	if r.recording.Get() {
		if preview := r.preview.Get(); preview != "" {
			return preview
		}
		return "请按下快捷键…"
	}
	return r.valueLabel()
}

// statusText 按宿主实际注册状态显示备用入口；未注入状态时不报告注册成功。
func (r *hotkeyRecorder) statusText() string {
	if !r.available() {
		return "快捷键设置不可用"
	}
	if r.recording.Get() {
		return "正在录入快捷键，按 Esc 取消"
	}
	if r.busy() {
		return "正在更新快捷键…"
	}
	state := core.HotKeyUnsupported
	if r.options.Status != nil {
		state = r.options.Status()
	}
	label := r.valueLabel()
	switch state {
	case core.HotKeyPending:
		return "正在注册 " + label + "…"
	case core.HotKeyRegistered:
		return "当前快捷键：" + label
	case core.HotKeyTaken:
		return label + " 已被占用；可使用托盘打开 NSpark"
	default:
		return "无法注册 " + label + "；可使用托盘打开 NSpark"
	}
}

// notice 优先展示局部无效录入，再显示宿主提供的固定失败说明。
func (r *hotkeyRecorder) notice() string {
	if problem := r.problem.Get(); problem != "" {
		return problem
	}
	if r.options.Notice != nil {
		return r.options.Notice()
	}
	return ""
}

// request 预设同样只发出宿主请求，不乐观保存或跳过正在执行的变更。
func (r *hotkeyRecorder) request(key string) {
	if r.menuDisabled() {
		return
	}
	r.problem.Set("")
	r.options.Change(key)
}

// generalSettingsPage 沿用 ZTools 的通用页布局，承载基础设置中的呼出快捷键、开机启动与插件恢复期。
// 页面作为独立 Func 挂载，局部按键及注册反馈不订阅外层设置 Dynamic。
func generalSettingsPage(scope *core.Scope, settings Options, colors settingsTheme) core.Node {
	colors.view = scope
	r := newHotkeyRecorder(scope, settings.Hotkey, settings.Visible)
	backup := settings.backup
	if backup == nil {
		backup = newBackupUI(scope)
	}
	return core.View{
		TestID: "app-settings-general",
		Style:  core.Style{Direction: core.Column, Gap: 20, Padding: core.All(32)},
		Children: []core.Node{
			core.Text{Content: "通用", Style: core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold}},
			core.View{
				TestID:    "app-settings-general-basic",
				Role:      core.RoleGroup,
				StyleFunc: colors.cardStyle,
				Style: core.Style{
					Direction: core.Column, Gap: 12, Padding: core.All(16),
					Background: colors.card, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
				},
				Children: []core.Node{
					core.Text{Content: "基础", Style: core.Style{Color: colors.subtle, FontSize: 13, FontWeight: core.FontWeightSemibold}},
					core.View{
						Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
						Children: []core.Node{
							core.View{
								Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1},
								Children: []core.Node{
									core.Text{Content: "呼出快捷键", Style: core.Style{Color: colors.text, FontSize: 14}},
									core.Text{Content: "设置全局快捷键来呼出应用", Style: core.Style{Color: colors.subtle, FontSize: 12}},
								},
							},
							r.control(colors),
							r.quickMenu(scope, colors),
						},
					},
					core.Text{
						TestID: "app-settings-hotkey-status", ContentFunc: r.statusText,
						Style: core.Style{Color: colors.subtle, FontSize: 12},
					},
					launchAtLoginRow(scope, settings.LaunchAtLogin, colors),
					pluginRecoveryRow(scope, settings.PluginRecovery, colors),
					autoPasteRow(scope, settings.AutoPaste, colors),
					pluginUpdateCheckRow(scope, settings.PluginUpdates, colors),
					telemetryRow(scope, settings.Telemetry, colors),
				},
			},
			core.Dynamic(func(*core.Scope) core.Node {
				message := r.notice()
				if message == "" {
					return nil
				}
				return core.Text{
					TestID: "app-settings-hotkey-error", Role: core.RoleAlert, Content: message,
					Style: core.Style{Color: colors.danger, FontSize: 12},
				}
			}),
			backup.section(colors),
			backup.dialog(colors),
		},
	}
}

// control 是可聚焦的原生按键录入节点；点击主动聚焦，主题重建会取消录入。
func (r *hotkeyRecorder) control(colors settingsTheme) core.Node {
	return core.View{
		TestID: "app-settings-hotkey", Ref: &r.ref, Role: core.RoleButton,
		Label: "呼出快捷键", Hint: "点击或按 Enter 录入，按 Esc 取消",
		Focusable: func() bool { return !r.disabled() }, Disabled: r.disabled,
		OnPress: func(core.PressEvent) { r.start() }, OnBlur: r.cancel,
		OnKeyDown: r.keyDown, OnKeyUp: r.keyUp,
		StyleFunc: func() core.Style {
			current := colors.surfaceColors()
			style := core.Style{
				Width: core.Pt(170), MinWidth: core.Pt(150), Height: core.Pt(34),
				Direction: core.Row, AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
				Padding: core.Symmetric(0, 10), Background: current.control, Color: colors.text,
				BorderWidth: 2, BorderColor: colors.border, CornerRadius: 6,
				Hover:        &core.Style{Background: current.hover},
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
			}
			if r.recording.Get() {
				style.Background, style.BorderColor = current.selected, colors.text
			}
			return style
		},
		Children: []core.Node{core.Text{ContentFunc: r.label, Style: core.Style{FontSize: 13}}},
	}
}

// quickMenu 把参考中的两项预设与恢复默认放在同一个快捷设置菜单。
// base.Menu 没有 Disabled 字段，因此由父节点传递禁用并在动作边界再次检查。
func (r *hotkeyRecorder) quickMenu(scope *core.Scope, colors settingsTheme) core.Node {
	open := core.NewSignal(scope, false)
	itemStyle := core.Style{
		Height: core.Pt(34), Direction: core.Row, AlignItems: core.AlignCenter,
		Padding: core.Symmetric(0, 12), CornerRadius: 4, Color: colors.text, FontSize: 13,
		Hover: &core.Style{Background: colors.hover}, Focus: &core.Style{Background: colors.hover},
	}
	item := func(testID, title, key string) core.Node {
		return base.MenuItem{
			TestID: testID, Style: itemStyle, StyleFunc: colors.itemStyle, Disabled: r.menuDisabled,
			OnSelect: func() { r.request(key) }, Children: []core.Node{core.Text{Content: title}},
		}
	}
	return core.View{
		Disabled: r.menuDisabled,
		Children: []core.Node{base.Menu{
			TestID: "app-settings-hotkey-quick", Label: "快捷设置", Open: open.Get,
			OnOpenChange: func(next bool, _ base.Reason) {
				if next && r.menuDisabled() {
					return
				}
				open.Set(next)
			},
			Align: core.AlignEnd, Offset: 4,
			Style: core.Style{
				Width: core.Pt(32), Height: core.Pt(32), Direction: core.Row,
				AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
				Background: colors.control, Color: colors.text, CornerRadius: 6,
				Hover:        &core.Style{Background: colors.hover},
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
			},
			StyleFunc: colors.controlStyle,
			Trigger:   core.Text{Content: "⚙", Style: core.Style{FontSize: 16, Color: colors.text}},
			PopupStyle: core.Style{
				Width: core.Pt(200), Background: colors.card, BorderWidth: 1,
				BorderColor: colors.border, CornerRadius: 6, Padding: core.All(4),
			},
			PopupStyleFunc: colors.popupStyle,
			Children: []core.Node{
				item("app-settings-hotkey-alt-space", "Alt + Space", DefaultHotkey),
				item("app-settings-hotkey-ctrl-space", "Ctrl + Space", "ctrl+space"),
				base.MenuSeparator{Style: core.Style{Height: core.Pt(1), Background: colors.border, Margin: core.Symmetric(4, 0)}},
				item("app-settings-hotkey-reset", "恢复默认", DefaultHotkey),
			},
		}},
	}
}

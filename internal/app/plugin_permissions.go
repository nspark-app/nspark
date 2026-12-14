package app

import (
	"context"
	"errors"
	"slices"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const pluginPermissionPromptHeight core.Points = 312

// pluginPermissionSnapshot 固定一次插件会话启动时的用户授权策略。
type pluginPermissionSnapshot struct {
	granted       []string
	pending       []string
	policyVersion uint64
}

// readPluginPermissionSnapshot 把设置存储中的授权整理为会话输入。
func readPluginPermissionSnapshot(cx *core.Scope, id string, declared []string) pluginPermissionSnapshot {
	permissions := settingsview.ReadPluginPermissions(cx, id, declared)
	return pluginPermissionSnapshot{
		granted: permissions.Granted, pending: permissions.Pending,
		policyVersion: permissions.PolicyVersion,
	}
}

func (host *launcherHost) capabilitiesChanged() {
	host.cx.Post(func() {
		if host.grantRevision != nil {
			host.grantRevision.Update(func(value uint64) uint64 { return value + 1 })
		}
	})
}

// pluginCapabilityGrants 按能力比较所有存活实例，关闭最后一个旧实例即清除提示。
// 动态搜索和迁移使用固定的受限 Host，不参与普通实例的授权比较。
func (host *launcherHost) pluginCapabilityGrants(record catalog.Record) settingsview.PluginPermissions {
	id, declared := record.Manifest.ID, record.Manifest.Capabilities
	permissions := settingsview.ReadPluginPermissions(host.cx, id, declared)
	if host.grantRevision != nil {
		host.grantRevision.Get()
	}
	compare := func(session pluginSession, granted []string) {
		if running, ok := session.(interface{ GrantedCapabilities() []string }); ok {
			granted = running.GrantedCapabilities()
		}
		for _, name := range declared {
			if slices.Contains(granted, name) != slices.Contains(permissions.Granted, name) &&
				!slices.Contains(permissions.RestartRequired, name) {
				permissions.RestartRequired = append(permissions.RestartRequired, name)
			}
		}
	}
	for _, instance := range host.live {
		runner := instance.runner
		if runner == nil {
			continue
		}
		runner.phase.Get()
		if runner.RunsPlugin(id) {
			compare(runner.session, runner.openingGrants)
		}
	}
	if tasks := host.noUIEntries; tasks != nil {
		tasks.taskRevision.Get()
		for task := range tasks.tasks {
			if task.record.Manifest.ID == id {
				compare(task.session, task.openingGrants)
			}
		}
	}
	return permissions
}

// permissionPromptHost 在 NSGo 图线程管理可取消的原生权限确认窗口。
type permissionPromptHost struct {
	cx       *core.Scope
	lookup   func(string) (catalog.Record, bool)
	requests map[*permissionPromptRequest]struct{}
	closed   bool
}

type permissionPromptRequest struct {
	host          *permissionPromptHost
	ctx           context.Context
	identity      pluginruntime.Identity
	pluginName    string
	capability    string
	policyVersion uint64
	result        chan permissionPromptResult
	stopCancel    func() bool
	window        *core.Window
	finished      bool
}

type permissionPromptResult struct {
	decision pluginruntime.CapabilityDecision
	err      error
}

// newPermissionPromptHost 创建绑定宿主 Scope 与已安装记录查找器的确认器。
func newPermissionPromptHost(cx *core.Scope, lookup func(string) (catalog.Record, bool)) *permissionPromptHost {
	return &permissionPromptHost{
		cx: cx, lookup: lookup, requests: make(map[*permissionPromptRequest]struct{}),
	}
}

// permissionPromptsFor 确保应用全生命周期只有一个权限确认窗口管理器。
func (h *launcherHost) permissionPromptsFor(cx *core.Scope) *permissionPromptHost {
	if h.permissionPrompts == nil {
		h.permissionPrompts = newPermissionPromptHost(cx, h.lookup)
		cx.Cleanup(h.permissionPrompts.Close)
	}
	return h.permissionPrompts
}

// Confirm 将后台 Host API 调用挂起，等待用户决定或调用方取消。
func (host *permissionPromptHost) Confirm(
	ctx context.Context,
	identity pluginruntime.Identity,
	name string,
	policyVersion uint64,
) (pluginruntime.CapabilityDecision, error) {
	if host == nil || host.cx == nil || ctx == nil || ctx.Err() != nil {
		return pluginruntime.CapabilityCanceled, context.Canceled
	}
	request := &permissionPromptRequest{
		host: host, ctx: ctx, identity: identity, capability: name,
		policyVersion: policyVersion, result: make(chan permissionPromptResult, 1),
	}
	request.stopCancel = context.AfterFunc(ctx, func() {
		host.cx.Post(func() { host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, true) })
	})
	host.cx.Post(func() { host.open(request) })
	select {
	case result := <-request.result:
		return result.decision, result.err
	case <-ctx.Done():
		host.cx.Post(func() { host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, true) })
		return pluginruntime.CapabilityCanceled, ctx.Err()
	}
}

func (host *permissionPromptHost) open(request *permissionPromptRequest) {
	if host.closed || request.ctx.Err() != nil || !host.matches(request) {
		host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, false)
		return
	}
	record, ok := host.lookup(request.identity.PluginID)
	if !ok {
		host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, false)
		return
	}
	request.pluginName = record.Manifest.Name
	host.requests[request] = struct{}{}
	request.window = desktop.OpenWindow(host.cx, core.WindowOptions{
		Title: "插件权限请求", Width: 460, Height: pluginPermissionPromptHeight,
	}, func(view *core.Scope) core.Node {
		if window := desktop.CurrentWindow(view); window != nil {
			window.OnClosing(view, func(*desktop.WindowClosing) {
				host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, false)
			})
		}
		return pluginPermissionPromptView(request)
	})
	if request.window == nil {
		host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, false)
		return
	}
	request.window.Focus()
}

// resolve 只在当前策略仍待决定时写入授权，并关闭对应确认窗口。
func (host *permissionPromptHost) resolve(request *permissionPromptRequest, decision pluginruntime.CapabilityDecision) {
	if request.finished {
		return
	}
	if decision == pluginruntime.CapabilityCanceled || request.ctx.Err() != nil || !host.matches(request) {
		host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, true)
		return
	}
	record, ok := host.lookup(request.identity.PluginID)
	if !ok {
		host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, true)
		return
	}
	allowed := decision == pluginruntime.CapabilityGranted
	if err := settingsview.SetPluginGrant(host.cx, record.Manifest.ID, record.Manifest.Capabilities, request.capability, allowed); err != nil {
		host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled, err: err}, true)
		return
	}
	host.finish(request, permissionPromptResult{decision: decision}, true)
}

// matches 拒绝插件禁用、更新或策略冲突后迟到的确认结果。
func (host *permissionPromptHost) matches(request *permissionPromptRequest) bool {
	if host == nil || host.closed || host.lookup == nil || request == nil || request.ctx.Err() != nil {
		return false
	}
	record, ok := host.lookup(request.identity.PluginID)
	if !ok || !record.Enabled || record.Manifest.ID != request.identity.PluginID ||
		record.Manifest.Version != request.identity.Version || record.TransactionID != request.identity.TransactionID ||
		!slices.Contains(record.Manifest.Capabilities, request.capability) ||
		!capability.NeedsConfirmation(request.capability) {
		return false
	}
	permissions := settingsview.ReadPluginPermissions(host.cx, record.Manifest.ID, record.Manifest.Capabilities)
	return permissions.PolicyVersion >= request.policyVersion && slices.Contains(permissions.Pending, request.capability)
}

// finish 幂等结束一次请求并按需销毁原生窗口。
func (host *permissionPromptHost) finish(
	request *permissionPromptRequest,
	result permissionPromptResult,
	closeWindow bool,
) {
	if request.finished {
		return
	}
	request.finished = true
	delete(host.requests, request)
	if request.stopCancel != nil {
		request.stopCancel()
	}
	window := request.window
	request.window = nil
	request.result <- result
	if closeWindow && window != nil {
		window.Close()
	}
}

// Close 取消全部尚未完成的权限请求。
func (host *permissionPromptHost) Close() {
	if host == nil || host.closed {
		return
	}
	host.closed = true
	for request := range host.requests {
		host.finish(request, permissionPromptResult{decision: pluginruntime.CapabilityCanceled}, true)
	}
}

// pluginPermissionPromptView 显示能力风险并区分允许、拒绝和取消。
func pluginPermissionPromptView(request *permissionPromptRequest) core.Node {
	name, description := pluginPermissionDescription(request.capability)
	button := func(testID, label string, decision pluginruntime.CapabilityDecision) core.Node {
		return base.Button{
			TestID: testID, Label: label, AutoFocus: decision == pluginruntime.CapabilityCanceled,
			Style: core.Style{
				Height: core.Pt(34), MinWidth: core.Pt(72), Padding: core.Symmetric(0, 10),
				AlignItems: core.AlignCenter, JustifyContent: core.JustifyCenter,
				BorderWidth: 1, BorderColor: core.RGB(0xB8BCC4), CornerRadius: 6,
				FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: core.RGB(0x2864DC), OutlineOffset: 2},
			},
			OnPress:  func(core.PressEvent) { request.host.resolve(request, decision) },
			Children: []core.Node{core.Text{Content: label}},
		}
	}
	return core.View{
		TestID:                   "plugin-permission-prompt",
		Role:                     core.RoleAlertDialog,
		Label:                    "插件请求敏感权限",
		AccessibilityDescription: request.identity.PluginID + " 请求 " + name + "。" + description,
		Style: core.Style{
			Direction: core.Column, Gap: 14, Padding: core.All(20),
		},
		Children: []core.Node{
			core.Text{
				TestID: "plugin-permission-title", Content: "插件请求敏感权限",
				Style: core.Style{FontSize: 18, FontWeight: core.FontWeightSemibold},
			},
			core.View{
				Style: core.Style{Direction: core.Column, Gap: 5},
				Children: []core.Node{
					core.Text{Content: "插件", Style: core.Style{FontSize: 11}},
					core.Text{TestID: "plugin-permission-plugin", Content: request.pluginName},
					core.Text{TestID: "plugin-permission-plugin-id", Content: request.identity.PluginID},
				},
			},
			core.View{
				Style: core.Style{Direction: core.Column, Gap: 5},
				Children: []core.Node{
					core.Text{Content: "请求权限", Style: core.Style{FontSize: 11}},
					core.Text{
						TestID: "plugin-permission-capability", Content: name,
						Style: core.Style{FontSize: 15, FontWeight: core.FontWeightSemibold},
					},
					core.Text{TestID: "plugin-permission-description", Content: description},
				},
			},
			core.Text{Content: "允许后会记住此决定；你也可以稍后在插件设置中更改。"},
			core.View{
				Style: core.Style{Direction: core.Row, Gap: 10, JustifyContent: core.JustifyEnd},
				Children: []core.Node{
					button("plugin-permission-cancel", "取消", pluginruntime.CapabilityCanceled),
					button("plugin-permission-deny", "拒绝并记住", pluginruntime.CapabilityDenied),
					button("plugin-permission-allow", "允许并记住", pluginruntime.CapabilityGranted),
				},
			},
		},
	}
}

func pluginPermissionDescription(name string) (string, string) {
	switch name {
	case capability.Resource:
		return "读取包内资源", "该插件可读取自身当前已安装版本中的包内资源，不访问用户指定文件。"
	case capability.FilesystemRead:
		return "读取文件", "该插件可读取你指定的普通文件；授权不限定在选择器曾选过的路径。"
	case capability.FilesystemWrite:
		return "写入文件", "该插件可在你指定的位置创建或覆盖普通文件；授权不限定在选择器曾选过的路径。"
	case capability.ProcessLaunch:
		return "运行辅助程序", "该插件可启动包内声明的辅助程序；程序以当前用户权限运行。"
	case capability.ProcessQuery:
		return "运行辅助程序并读取结果", "该插件可运行包内声明的辅助程序并读取受限输出；程序以当前用户权限运行。"
	default:
		return name, "插件请求宿主执行一项需要单独确认的操作。"
	}
}

var errPermissionPromptUnavailable = errors.New("app: plugin permission prompt is unavailable")

package app

import (
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

func TestPermissionPromptDecisionsPersistAndRejectStaleIdentity(test *testing.T) {
	tests := []struct {
		name         string
		button       string
		stale        bool
		staleVersion bool
		decision     pluginruntime.CapabilityDecision
		granted      bool
		pending      bool
	}{
		{name: "grant", button: "plugin-permission-allow", decision: pluginruntime.CapabilityGranted, granted: true},
		{name: "deny", button: "plugin-permission-deny", decision: pluginruntime.CapabilityDenied},
		{name: "cancel", button: "plugin-permission-cancel", decision: pluginruntime.CapabilityCanceled, pending: true},
		{name: "stale plugin", button: "plugin-permission-allow", stale: true, decision: pluginruntime.CapabilityCanceled, pending: true},
		{name: "stale version", button: "plugin-permission-allow", staleVersion: true, decision: pluginruntime.CapabilityCanceled, pending: true},
	}
	for _, testCase := range tests {
		test.Run(testCase.name, func(test *testing.T) {
			record := pluginSearchRecord(test, "dev.fixture.permission", true)
			record.Manifest.Capabilities = []string{capability.FilesystemRead}
			var scope *core.Scope
			var host *permissionPromptHost
			app := nsgotest.StartApp(test, func(cx *core.Scope) {
				scope = cx
				host = newPermissionPromptHost(cx, func(id string) (catalog.Record, bool) {
					if id != record.Manifest.ID {
						return catalog.Record{}, false
					}
					return record.Clone(), true
				})
				cx.Cleanup(host.Close)
			}, testDesktopEnvironment())

			result := make(chan permissionPromptResult, 1)
			identity := pluginruntime.Identity{
				PluginID: record.Manifest.ID, Version: record.Manifest.Version,
				TransactionID: record.TransactionID,
			}
			go func() {
				decision, err := host.Confirm(test.Context(), identity, capability.FilesystemRead, 0)
				result <- permissionPromptResult{decision: decision, err: err}
			}()
			window := waitPermissionPrompt(test, app)
			if window.Find("id:plugin-permission-plugin").Text != record.Manifest.Name ||
				window.Find("id:plugin-permission-plugin-id").Text != record.Manifest.ID ||
				window.Find("id:plugin-permission-capability").Text != "读取文件" {
				test.Fatal("权限提示未显示宿主确认的插件身份和权限说明")
			}
			if testCase.stale || testCase.staleVersion {
				app.Post(func() {
					record.Enabled = !testCase.stale
					if testCase.staleVersion {
						record.Manifest.Version = "2.0.0"
					}
				})
				app.Settle()
			}
			window.Press("id:" + testCase.button)
			select {
			case got := <-result:
				if got.err != nil || got.decision != testCase.decision {
					test.Fatalf("Confirm() = %v, %v，期望 %v", got.decision, got.err, testCase.decision)
				}
			case <-time.After(2 * time.Second):
				test.Fatal("权限提示没有结束等待中的 Host API 请求")
			}

			var permissions settingsview.PluginPermissions
			app.Post(func() {
				permissions = settingsview.ReadPluginPermissions(scope, record.Manifest.ID, record.Manifest.Capabilities)
			})
			app.Settle()
			if slices.Contains(permissions.Granted, capability.FilesystemRead) != testCase.granted ||
				slices.Contains(permissions.Pending, capability.FilesystemRead) != testCase.pending {
				test.Fatalf("权限决定持久化错误：%+v", permissions)
			}
			wantPolicyVersion := uint64(0)
			if testCase.decision != pluginruntime.CapabilityCanceled && !testCase.stale {
				wantPolicyVersion = 1
			}
			if permissions.PolicyVersion != wantPolicyVersion {
				test.Fatalf("授权策略版本 = %d，期望 %d", permissions.PolicyVersion, wantPolicyVersion)
			}
		})
	}
}

func waitPermissionPrompt(test *testing.T, app *nsgotest.App) *nsgotest.Surface {
	test.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, surface := range app.Surfaces() {
			if surface.Config().Title == "插件权限请求" {
				return surface
			}
		}
		time.Sleep(time.Millisecond)
	}
	test.Fatal("没有显示插件权限确认窗口")
	return nil
}

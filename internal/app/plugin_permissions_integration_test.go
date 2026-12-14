//go:build integration

package app

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/plugin/project"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

const permissionLifecycleKeyword = "permission-lifecycle-e2e"

// TestPluginPermissionLifecycle 更新新增敏感能力后验证确认、撤销快照与重启授权。
func TestPluginPermissionLifecycle(test *testing.T) {
	requireWindowsStore(test)

	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = capability.Supported()
	firstPackage := permissionLifecyclePackage(test, policy, "1.0.0", nil, `import { mount, Text } from "nsgo";
mount(() => <Text>旧版本</Text>);`)
	secretPath := filepath.Join(test.TempDir(), "permission-secret.txt")
	secret := []byte("authorized-session")
	if err := os.WriteFile(secretPath, secret, 0o600); err != nil {
		test.Fatal(err)
	}
	secondPackage := permissionLifecyclePackage(test, policy, "2.0.0", []string{capability.FilesystemRead}, permissionLifecycleSource(secretPath))
	wantData := base64.StdEncoding.EncodeToString(secret)

	root := test.TempDir()
	var scope *core.Scope
	var receivePackages func([]string)
	application := New(nil, noApplications, nil, nil, nil, installflow.Options{
		Policy: policy,
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			return install.OpenStore(ctx, root)
		},
	})
	app := nsgotest.StartApp(test, func(cx *core.Scope) {
		// 留存应用作用域以通过正式设置存储合同切换授权策略。
		scope = cx
		receivePackages = application.start(test.Context(), cx)
	}, testDesktopEnvironment())
	panel := launcherPanel(test, app)
	panel.WaitFor("id:launcher-query", 3*time.Second)
	importPackage := func(filename, version string) {
		test.Helper()
		if nsgotest.Target() == "" {
			app.PickFiles = func(_ nsgotest.FilePick) []core.File {
				return []core.File{{Path: filename}}
			}
			panel.Press("id:plugin-import-more")
			panel.Press("id:plugin-import-local")
		} else {
			// 原生文件框不使用 PickFiles 测试钩子，经宿主文件交付入口送入临时包。
			app.Post(func() { receivePackages([]string{filename}) })
		}
		panel.WaitFor("id:plugin-preview", 3*time.Second)
		if got := panel.Find("id:plugin-preview-version").Text; got != version {
			test.Fatalf("包 %q 预览版本 = %q，期望 %q", filename, got, version)
		}
	}
	panel.Press("id:launcher-brand")
	panel.Press("id:app-settings-nav-plugins")
	panel.WaitFor("id:plugin-list-empty", 3*time.Second)
	importPackage(firstPackage, "1.0.0")
	permissionLifecycleConfirm(test, panel)

	importPackage(secondPackage, "2.0.0")
	if got := panel.Find("id:plugin-preview-added-capabilities").Text; got != "读取文件" {
		test.Fatalf("更新新增能力 = %q，期望提示读取文件", got)
	}
	if got := panel.Find("id:plugin-preview-current-version").Text; got != "1.0.0" {
		test.Fatalf("更新前插件版本 = %q，期望 1.0.0", got)
	}
	permissionLifecycleConfirm(test, panel)
	var permissions settingsview.PluginPermissions
	app.Post(func() {
		permissions = settingsview.ReadPluginPermissions(scope, runnerTestID, []string{capability.FilesystemRead})
	})
	app.Settle()
	if len(permissions.Pending) != 1 || permissions.Pending[0] != capability.FilesystemRead {
		test.Fatalf("新增敏感能力安装后的授权状态 = %+v", permissions)
	}
	panel.Key("Escape")
	panel.WaitFor("id:launcher-query", time.Second)

	openPermissionLifecyclePlugin(test, panel)
	panel.Press("id:permission-lifecycle-read")
	prompt := waitPermissionPrompt(test, app)
	prompt.Press("id:plugin-permission-allow")
	panel.WaitUntil(5*time.Second, func() bool {
		return panel.Find("id:permission-lifecycle-result").Text == "success:1:"+wantData
	})

	setPermissionLifecycleGrant(test, app, scope, false)
	if got := panel.Find("id:permission-lifecycle-result").Text; got != "success:1:"+wantData {
		test.Fatalf("撤销授权前当前实例结果 = %q", got)
	}
	panel.Press("id:permission-lifecycle-read")
	panel.WaitUntil(5*time.Second, func() bool {
		return panel.Find("id:permission-lifecycle-result").Text == "success:2:"+wantData
	})
	panel.Key("Escape")
	panel.WaitFor("id:launcher-query", time.Second)

	openPermissionLifecyclePlugin(test, panel)
	panel.Press("id:permission-lifecycle-read")
	panel.WaitUntil(5*time.Second, func() bool {
		return panel.Find("id:permission-lifecycle-result").Text == "blocked:1"
	})
	for _, surface := range app.Surfaces() {
		if surface.Config().Title == "插件权限请求" {
			test.Fatal("已撤销的能力不应在重启后自动重新提示")
		}
	}

	setPermissionLifecycleGrant(test, app, scope, true)
	panel.Press("id:permission-lifecycle-read")
	panel.WaitUntil(5*time.Second, func() bool {
		return panel.Find("id:permission-lifecycle-result").Text == "blocked:2"
	})
	panel.Key("Escape")
	panel.WaitFor("id:launcher-query", time.Second)

	openPermissionLifecyclePlugin(test, panel)
	panel.Press("id:permission-lifecycle-read")
	panel.WaitUntil(5*time.Second, func() bool {
		return panel.Find("id:permission-lifecycle-result").Text == "success:1:"+wantData
	})
}

func permissionLifecyclePackage(test *testing.T, policy install.Policy, version string, capabilities []string, source string) string {
	test.Helper()
	directory := test.TempDir()
	value := pluginSearchRecord(test, runnerTestID, true).Manifest
	value.Name = "权限生命周期夹具"
	value.Version = version
	value.Keywords = []string{permissionLifecycleKeyword}
	value.Capabilities = capabilities
	data, err := json.Marshal(value)
	if err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, manifest.Filename), data, 0o600); err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "main.tsx"), []byte(source), 0o600); err != nil {
		test.Fatal(err)
	}
	archive := filepath.Join(test.TempDir(), "permission-lifecycle.nspp")
	if _, err := project.Pack(test.Context(), directory, archive, project.PackOptions{Source: "main.tsx", Policy: policy}); err != nil {
		test.Fatal(err)
	}
	return archive
}

func permissionLifecycleSource(path string) string {
	return fmt.Sprintf(`import { host, mount, signal, Text, View } from "nsgo";
import { Button } from "nsgo/ui";
const result = signal("idle");
let attempt = 0;
mount(() => <View>
  <Text testID="permission-lifecycle-result">{result()}</Text>
  <Button testID="permission-lifecycle-read" text="读取授权文件" onPress={async () => {
    attempt++;
    result.set("reading:" + attempt);
    try {
      const value = await host.call("filesystem.read", {version: 1, path: %q});
      result.set("success:" + attempt + ":" + value.data);
    } catch (_) {
      result.set("blocked:" + attempt);
    }
  }} />
</View>);`, path)
}

func permissionLifecycleConfirm(test *testing.T, panel *nsgotest.Surface) {
	test.Helper()
	panel.Press("id:plugin-risk-open")
	panel.Press("id:plugin-risk-confirm")
	panel.WaitFor("id:plugin-install-complete", 3*time.Second)
	panel.Press("id:plugin-install-done")
	panel.WaitFor("id:plugin-list", 3*time.Second)
}

func openPermissionLifecyclePlugin(test *testing.T, panel *nsgotest.Surface) {
	test.Helper()
	if panel.Find("id:launcher-query").Text != "" {
		panel.Clear("id:launcher-query")
	}
	panel.Type("id:launcher-query", permissionLifecycleKeyword)
	panel.WaitFor("id:launcher-results >> role:option 权限生命周期夹具", 3*time.Second)
	panel.Press("id:launcher-results >> role:option 权限生命周期夹具")
	panel.WaitFor("id:permission-lifecycle-result", 5*time.Second)
}

func setPermissionLifecycleGrant(test *testing.T, app *nsgotest.App, scope *core.Scope, granted bool) {
	test.Helper()
	var err error
	app.Post(func() {
		err = settingsview.SetPluginGrant(scope, runnerTestID, []string{capability.FilesystemRead}, capability.FilesystemRead, granted)
	})
	app.Settle()
	if err != nil {
		test.Fatalf("保存插件文件读取授权 = %v", err)
	}
}

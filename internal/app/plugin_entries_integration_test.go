//go:build windows && integration

package app

import (
	"context"
	"encoding/json/v2"
	"net/url"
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
)

// 同一个真实包既能按用户选择执行一次性任务，也能响应 mainPush 并进入正文。
// 动态查询会话没有 plugin.entry 或存储权限，只有普通入口能访问持久化数据。
const pluginEntriesSource = `import { host, mount, signal, Text } from "nsgo";
const output = signal("ready");
mount(() => <Text testID="entry-output">{output}</Text>);
host.on("plugin.search.query", async query => {
  await host.call("plugin.search.results", {
    version: 1, requestId: query.requestId,
    results: [{id: "item1", title: "联想结果" + query.query}]
  });
});
host.on("plugin.search.select", async selection => {
  await host.call("plugin.search.selectResult", {
    version: 1, requestId: selection.requestId, enter: selection.item.id === "item1"
  });
});
host.call("plugin.entry").then(async entry => {
  if (entry.code === "quick") {
    await host.call("plugin.storage.setItem", {
      version: 1, key: "result", value: entry.code + "/" + entry.params.mode
    });
    host.post("plugin.entry.complete");
  } else if (entry.code === "suggest") {
    output.set(entry.code + "/" + entry.input.dynamic.itemId + "/" + entry.input.dynamic.title);
  }
}, () => {});`

func TestPluginPackageSearchAndHiddenEntries(test *testing.T) {
	if nsgotest.Target() != "" {
		test.Skip("托盘模拟和文件拖放使用无头宿主")
	}
	projectDir := test.TempDir()
	value := pluginSearchRecord(test, "dev.fixture.entries", true).Manifest
	value.Capabilities = []string{capability.Storage}
	value.Entries = []manifest.Entry{
		{Code: "quick", Title: "快速保存", Mode: manifest.EntryModeNone, Params: map[string]string{"mode": "compact"}},
		{Code: "suggest", Title: "联想", MainPush: true, Type: "text"},
	}
	data, err := json.Marshal(value)
	if err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, manifest.Filename), data, 0o600); err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "main.tsx"), []byte(pluginEntriesSource), 0o600); err != nil {
		test.Fatal(err)
	}
	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = capability.Supported()
	archive := filepath.Join(test.TempDir(), "entries.nspp")
	if _, err := project.Pack(test.Context(), projectDir, archive, project.PackOptions{Source: "main.tsx", Policy: policy}); err != nil {
		test.Fatal(err)
	}
	root := test.TempDir()
	opened := make(chan *install.Store, 1)
	application := New(nil, noApplications, nil, nil, nil, installflow.Options{
		Policy: policy,
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			store, err := install.OpenStore(ctx, root)
			if err == nil {
				opened <- store
			}
			return store, err
		},
	})
	app := nsgotest.StartApp(test, func(scope *core.Scope) { application.start(test.Context(), scope) }, testDesktopEnvironment())
	panel := launcherPanel(test, app)
	panel.Press("id:launcher-brand")
	panel.Press("id:app-settings-nav-plugins")
	panel.WaitFor("id:plugin-list-empty", 5*time.Second)
	uri := (&url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(archive)}).String()
	panel.DropFiles("id:plugin-list-empty", uri)
	panel.WaitFor("id:plugin-preview", 5*time.Second)
	panel.Press("id:plugin-risk-open")
	panel.Press("id:plugin-risk-confirm")
	panel.WaitFor("id:plugin-install-complete", 5*time.Second)
	panel.Press("id:plugin-install-done")
	panel.WaitFor("id:plugin-list", time.Second)
	panel.Key("Escape")
	panel.WaitFor("id:launcher-query", time.Second)
	storage, err := (<-opened).PluginStorage(value.ID)
	if err != nil {
		test.Fatal(err)
	}
	panel.Type("id:launcher-query", "快速保存")
	panel.WaitFor("role:option 快速保存", time.Second)
	if _, found, err := storage.GetItem(test.Context(), "result"); err != nil || found || len(windowSurfaces(app)) != 1 {
		test.Fatalf("静态匹配提前运行了插件，found=%v, err=%v", found, err)
	}
	panel.Key("Enter")
	panel.WaitForGone("id:launcher-query", time.Second)
	app.WaitUntil(5*time.Second, func() bool {
		result, found, err := storage.GetItem(test.Context(), "result")
		return err == nil && found && result == "quick/compact" && len(windowSurfaces(app)) == 1
	})
	app.ClickTrayTitle("NSpark", core.MouseButtonLeft)
	panel.WaitFor("id:launcher-query", time.Second)
	panel.Type("id:launcher-query", "联想123")
	app.Advance(dynamicSearchDebounce + time.Second)
	panel.WaitFor("role:option 联想结果联想123", 5*time.Second)
	windows := windowSurfaces(app)
	if len(windows) != 2 {
		test.Fatalf("动态查询时的窗口数 = %d，期望 2", len(windows))
	}
	for _, window := range windows {
		if window.Config().ID != panel.Config().ID && (!window.Config().Hidden || !window.Config().SkipTaskbar) {
			test.Fatal("动态查询窗口未隐藏或未标记跳过任务栏")
		}
	}
	panel.Key("Enter")
	panel.WaitFor("text:suggest/item1/联想结果联想123", 5*time.Second)
	panel.Key("Escape")
	panel.WaitFor("id:launcher-query", time.Second)
	app.Advance(dynamicSessionIdle + time.Second)
	app.WaitUntil(time.Second, func() bool { return len(windowSurfaces(app)) == 1 })
}

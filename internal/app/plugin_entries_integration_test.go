//go:build windows && integration

package app

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"image"
	"image/png"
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
	settingsview "github.com/nspark-dev/nspark/internal/settings"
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
  } else if (entry.code === "paste-text") {
    output.set(entry.input.text === "  处理原文\r\n第二行🌟  " ? "text-ok" : "wrong-text");
  } else if (entry.code === "paste-image") {
    output.set(entry.input.text ? "unexpected-text" : entry.input.image);
  } else if (entry.code === "paste-files") {
    const [file, folder] = entry.input.files;
    const valid = !entry.input.text && entry.input.files.length === 2 && !file.directory && folder.directory &&
      file.name === "报告 #1.custom" && file.path === folder.path + "\\" + file.name;
    output.set(valid ? "files-ok" : "wrong-files");
  }
}, () => {});`

func packPluginEntries(test *testing.T, value manifest.Manifest, source string) (install.Policy, string) {
	test.Helper()
	projectDir := test.TempDir()
	data, err := json.Marshal(value)
	if err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, manifest.Filename), data, 0o600); err != nil {
		test.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "main.tsx"), []byte(source), 0o600); err != nil {
		test.Fatal(err)
	}
	policy := installflow.DefaultPolicy()
	policy.Host.Capabilities = capability.Supported()
	archive := filepath.Join(test.TempDir(), "entries.nspp")
	if _, err := project.Pack(test.Context(), projectDir, archive, project.PackOptions{Source: "main.tsx", Policy: policy}); err != nil {
		test.Fatal(err)
	}
	return policy, archive
}

func TestNoUIEntryFailureReachesAboutPage(test *testing.T) {
	value := pluginSearchRecord(test, "dev.fixture.no-ui-error", true).Manifest
	value.Entries = []manifest.Entry{{Code: "fail", Title: "失败任务", Mode: manifest.EntryModeNone}}
	policy, archive := packPluginEntries(test, value, `throw new Error("private-task-input");`)
	root := test.TempDir()
	store, err := install.OpenStore(test.Context(), root)
	if err != nil {
		test.Fatal(err)
	}
	commitMigrationFixture(test, store, policy, archive)
	if err := store.Close(); err != nil {
		test.Fatal(err)
	}
	application := New(nil, noApplications, nil, nil, nil, installflow.Options{
		Policy: policy,
		OpenStore: func(ctx context.Context, _ string) (*install.Store, error) {
			return install.OpenStore(ctx, root)
		},
	})
	app := nsgotest.StartApp(test, func(scope *core.Scope) { application.start(test.Context(), scope) }, testDesktopEnvironment())
	panel := launcherPanel(test, app)
	panel.WaitFor("id:launcher-query", 3*time.Second)
	panel.Type("id:launcher-query", "失败任务")
	panel.WaitFor("role:option 失败任务", 3*time.Second)
	panel.Key("Enter")
	panel.WaitForGone("id:launcher-query", 3*time.Second)
	app.Post(func() { application.openSettingsSection(settingsview.SectionAbout) })
	const selector = "id:app-settings-about-last-plugin-error"
	panel.WaitFor(selector, 5*time.Second)
	if got := panel.Find(selector).Text; got != "最近插件错误：无界面插件任务执行失败。(NSP-PLUGIN-004)" {
		test.Fatalf("关于页错误信息 = %q", got)
	}
	app.WaitUntil(3*time.Second, func() bool { return len(windowSurfaces(app)) == 1 })
	panel.Key("Escape")
	panel.WaitFor("id:launcher-query", 3*time.Second)
}

func TestPluginPackageSearchAndHiddenEntries(test *testing.T) {
	if target := nsgotest.Target(); target != "" && target != "windows" {
		test.Skip("安装存储需要 Windows")
	}
	native := nsgotest.Target() == "windows"
	value := pluginSearchRecord(test, "dev.fixture.entries", true).Manifest
	value.Capabilities = []string{capability.Storage}
	value.Entries = []manifest.Entry{
		{Code: "quick", Title: "快速保存", Mode: manifest.EntryModeNone, Params: map[string]string{"mode": "compact"}},
		{Code: "suggest", Title: "联想", MainPush: true, Type: "text"},
		{Code: "paste-text", Title: "接收原文", Type: "regex", Regex: "处理原文"},
		{Code: "paste-image", Title: "接收图片", Type: "img"},
		{Code: "paste-files", Title: "接收文件和目录", Type: "files", MinLength: 2, MaxLength: 2},
	}
	policy, archive := packPluginEntries(test, value, pluginEntriesSource)
	root := test.TempDir()
	if native {
		// NSGo 只在无头模式支持模拟拖放。原生窗口从已确认安装的同一包启动。
		store, err := install.OpenStore(test.Context(), root)
		if err != nil {
			test.Fatal(err)
		}
		commitMigrationFixture(test, store, policy, archive)
		if err := store.Close(); err != nil {
			test.Fatal(err)
		}
	}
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
	panel.WaitFor("id:launcher-query", 3*time.Second)
	if !native {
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
	}
	app.WaitUntil(5*time.Second, func() bool { return len(opened) != 0 })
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
	if native {
		// 原生目标不提供托盘模拟，通过已注册的设置入口唤回同一个启动器。
		panel.WaitUntil(time.Second, func() bool { return !panel.WindowState().Visible })
		app.Post(func() { application.openSettingsSection(settingsview.SectionPlugins) })
		panel.WaitFor("id:plugin-list", 3*time.Second)
		panel.Key("Escape")
	} else {
		app.ClickTrayTitle("NSpark", core.MouseButtonLeft)
	}
	panel.WaitFor("id:launcher-query", time.Second)
	panel.Type("id:launcher-query", "联想123")
	settleLauncherSearch(app)
	app.Advance(dynamicSearchDebounce + 50*time.Millisecond)
	panel.WaitFor("role:option 联想结果联想123", 5*time.Second)
	windows := windowSurfaces(app)
	if len(windows) != 2 {
		test.Fatalf("动态查询时的窗口数 = %d，期望 2", len(windows))
	}
	for _, window := range windows {
		if window.Config().ID == panel.Config().ID {
			continue
		}
		if !window.Config().Hidden || !window.Config().SkipTaskbar {
			test.Fatal("动态查询窗口未隐藏或未标记跳过任务栏")
		}
		if native {
			if state := window.WindowState(); state.Visible || state.Focused {
				test.Fatalf("隐藏会话显示或获取了焦点：%+v", state)
			}
		}
	}
	panel.Key("Enter")
	panel.WaitFor("text:suggest/item1/联想结果联想123", 5*time.Second)
	panel.Key("Escape")
	panel.WaitFor("id:launcher-query", time.Second)
	if panel.Find("id:launcher-query").Text != "" {
		panel.Clear("id:launcher-query")
		settleLauncherSearch(app)
	}
	checkPackagePaste(test, application, panel)
	app.Advance(dynamicSessionIdle + time.Second)
	app.WaitUntil(time.Second, func() bool { return len(windowSurfaces(app)) == 1 })
}

// 无头测试走搜索框粘贴事件。原生目标直接注入宿主快照，避免覆盖系统剪贴板。
func checkPackagePaste(test *testing.T, application *Application, panel *nsgotest.Surface) {
	test.Helper()
	directory := test.TempDir()
	path := filepath.Join(directory, "报告 #1.custom")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		test.Fatal(err)
	}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewGray(image.Rect(0, 0, 3, 2))); err != nil {
		test.Fatal(err)
	}
	for _, scenario := range []struct {
		title string
		event core.PasteEvent
		want  string
	}{
		{title: "接收原文", event: core.PasteEvent{Text: "  处理原文\r\n第二行🌟  "}, want: "text-ok"},
		{title: "接收图片", event: core.PasteEvent{
			Text: "附带文本", Files: []core.PastedFile{{MIME: "image/png", Data: picture.Bytes()}},
		}, want: base64.StdEncoding.EncodeToString(picture.Bytes())},
		{title: "接收文件和目录", event: core.PasteEvent{
			Text: "附带路径", URIs: []string{clipboardTestURI(path), clipboardTestURI(directory)},
		}, want: "files-ok"},
	} {
		if nsgotest.Target() == "windows" {
			panel.Post(func() { application.pasteClipboard(scenario.event) })
		} else {
			panel.Paste("id:launcher-query", scenario.event)
		}
		panel.WaitFor("role:option "+scenario.title, 3*time.Second)
		panel.Key("Enter")
		panel.WaitFor("id:entry-output", 5*time.Second)
		panel.WaitUntil(3*time.Second, func() bool { return panel.Find("id:entry-output").Text == scenario.want })
		panel.Key("Escape")
		panel.WaitFor("id:launcher-query", time.Second)
	}
}

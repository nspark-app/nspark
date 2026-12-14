//go:build windows && integration

package runtime

import (
	"encoding/base64"
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const windowPluginSource = `import { mount, signal, Text, View, host } from "nsgo";
export function Child(props) {
  const entry = signal("ready");
  const storage = signal("waiting");
  const resource = signal("waiting");
  host.on("plugin.entry.update", value => entry.set(JSON.stringify(value)));
  host.call("plugin.storage.setItem", {version: 1, key: "subwindow", value: "written"})
    .then(() => storage.set("written"), error => storage.set("error:" + error.code));
  host.call("plugin.resource.read", {version: 1, path: "assets/data.bin"})
    .then(result => resource.set(result.data), error => resource.set("error:" + error.code));
  return <View>
    <Text testID="plugin-child-window">{props.label}</Text>
    <Text testID="plugin-child-entry-update">{entry}</Text>
    <Text testID="plugin-child-storage">{storage()}</Text>
    <Text testID="plugin-child-resource">{resource()}</Text>
  </View>;
}
const output = signal("waiting");
let windowId;
async function createWindow() {
  try {
    const created = await host.call("window.create", {
      version: 1, title: "NSpark 子窗口 Host API", export: "Child", props: {label: "子窗口内容"}
    });
    windowId = created.windowId;
    const focused = await host.call("window.manage", {
      version: 1, windowId: created.windowId, operation: "focus"
    });
    output.set(JSON.stringify({created, focused}));
  } catch (error) {
    output.set(JSON.stringify({code: error.code, message: error.message}));
  }
}
async function closeWindow() {
  const result = await host.call("window.manage", {version: 1, windowId, operation: "close"});
  output.set(result.closed ? "closed" : "still open");
}
mount(() => <View>
  <Text testID="create-plugin-window" onPress={createWindow}>创建子窗口</Text>
  <Text testID="close-plugin-window" onPress={closeWindow}>关闭子窗口</Text>
  <Text testID="plugin-window-result">{output()}</Text>
</View>);`

func TestWindowHostCreatesAndManagesNativePluginWindow(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生窗口")
	}
	code := compileSessionSource(t, windowPluginSource)
	store, record, root := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage, capability.WindowCreateManage, capability.Resource}
		record.Manifest.Singleton = true
		record.Manifest.Entries = []manifest.Entry{{Code: "clock", Title: "Clock"}}
	})
	data := []byte("child resource")
	writeResourceFixture(t, root, record, data)
	options := sessionOptions()
	options.EntryCode = "clock"
	options.Storage = store
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		desktop.OpenWindow(cx, desktop.WindowOptions{Title: "NSpark 主测试窗口", Width: 480, Height: 320}, func(windowScope *core.Scope) core.Node {
			node, err := session.Mount(windowScope)
			if err != nil {
				panic(err)
			}
			return node
		})
	})
	main := app.Surface("title:NSpark 主测试窗口")
	main.WaitFor("id:create-plugin-window", 5*time.Second)
	main.Press("id:create-plugin-window")
	main.WaitUntil(5*time.Second, func() bool {
		return main.Find("id:plugin-window-result").Text != "waiting"
	})
	result := main.Find("id:plugin-window-result").Text
	if strings.Contains(result, "ERR_") {
		t.Fatalf("window host error = %q", result)
	}
	var decoded struct {
		Created struct {
			WindowID string `json:"windowId"`
		} `json:"created"`
		Focused struct {
			WindowID string `json:"windowId"`
			Closed   bool   `json:"closed"`
		} `json:"focused"`
	}
	if err := json.Unmarshal([]byte(result), &decoded); err != nil || decoded.Created.WindowID == "" {
		t.Fatalf("window host result = %q, decode error = %v", result, err)
	}
	if decoded.Focused.WindowID != decoded.Created.WindowID || decoded.Focused.Closed {
		t.Fatalf("window manage focus result = %+v, create result = %+v", decoded.Focused, decoded.Created)
	}
	child := app.Surface("title:NSpark 子窗口 Host API")
	child.WaitFor("id:plugin-child-window", 5*time.Second)
	if got := child.Find("id:plugin-child-window").Text; got != "子窗口内容" {
		t.Fatalf("child window text = %q", got)
	}
	child.WaitUntil(5*time.Second, func() bool {
		return child.Find("id:plugin-child-storage").Text != "waiting"
	})
	if got := child.Find("id:plugin-child-storage").Text; got != "written" {
		t.Fatalf("subwindow storage result = %q", got)
	}
	child.WaitUntil(5*time.Second, func() bool {
		return child.Find("id:plugin-child-resource").Text != "waiting"
	})
	if got := child.Find("id:plugin-child-resource").Text; got != base64.StdEncoding.EncodeToString(data) {
		t.Fatalf("subwindow resource result = %q", got)
	}
	pluginData, err := store.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if value, found, err := pluginData.GetItem(t.Context(), "subwindow"); err != nil || !found || value != "written" {
		t.Fatalf("subwindow storage value = (%q, %v, %v)", value, found, err)
	}
	if got := child.Find("id:plugin-child-entry-update").Text; got != "ready" {
		t.Fatalf("child entry update initial state = %q", got)
	}
	if err := session.UpdateEntry("countdown", map[string]string{"mode": "compact"}, &EntryInput{Text: "25 分钟"}); err != nil {
		t.Fatalf("UpdateEntry() error = %v", err)
	}
	child.WaitUntil(5*time.Second, func() bool {
		return strings.Contains(child.Find("id:plugin-child-entry-update").Text, `"code":"countdown"`)
	})
	if got := child.Find("id:plugin-child-entry-update").Text; !strings.Contains(got, `"version":1`) ||
		!strings.Contains(got, `"mode":"compact"`) || !strings.Contains(got, `"text":"25 分钟"`) {
		t.Fatalf("child entry update event = %q", got)
	}
	if state := child.WindowState(); !state.Visible {
		t.Fatalf("created child window is not visible: %+v", state)
	}
	main.Press("id:close-plugin-window")
	main.WaitUntil(5*time.Second, func() bool {
		return main.Find("id:plugin-window-result").Text == "closed"
	})
	bridge := session.windows
	bridge.mu.Lock()
	_, retained := bridge.owners[decoded.Created.WindowID]
	bridge.mu.Unlock()
	if retained || bridge.registry.Count() != 0 {
		t.Fatal("程序化关闭后仍保留子窗口或归属作用域")
	}
	// 重新创建后关闭会话，验证无需插件显式关闭最后一个子窗口。
	main.Press("id:create-plugin-window")
	main.WaitUntil(5*time.Second, func() bool {
		return strings.Contains(main.Find("id:plugin-window-result").Text, `"focused"`)
	})
	app.Surface("title:NSpark 子窗口 Host API").WaitFor("id:plugin-child-window", 5*time.Second)
	session.Close()
	app.WaitUntil(3*time.Second, func() bool {
		if !sessionDone(session) {
			return false
		}
		for _, surface := range app.Surfaces() {
			if surface.Config().Title == "NSpark 子窗口 Host API" {
				return false
			}
		}
		return true
	})
	if state := session.State(); state.Err != nil {
		t.Fatalf("normal window session close = %+v", state)
	}
}

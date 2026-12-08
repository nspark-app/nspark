//go:build integration

package app

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

const uiPluginID = "dev.fixture.ui"

// TestPluginRunnerRunsInstalledUIBundle 走正式安装器与真实 TSX 会话：
// 从搜索结果打开插件、在主面板内渲染 nsgo/ui 组件并交互，最后返回搜索。
func TestPluginRunnerRunsInstalledUIBundle(t *testing.T) {
	h := startHostInstallHarness(t)
	record := pluginSearchRecord(t, uiPluginID, true)
	record.Manifest.Name = "界面夹具插件"
	record.Manifest.Description = "内嵌运行面板夹具"
	record.Manifest.Keywords = []string{"界面互动"}
	code, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(`import { mount, signal, Text, View } from "nsgo";
import { Button } from "nsgo/ui";
const count = signal(0);
mount(() => (
	<View>
		<Text testID="plugin-ui-value">{String(count())}</Text>
		<Button testID="plugin-ui-add" text="增加" onPress={() => count.set(count() + 1)} />
	</View>
));`)}}, "main.tsx")
	if err != nil {
		t.Fatal(err)
	}
	writeUIPluginInstallation(t, h.root, record, code)
	h.app.Post(h.startup)
	h.app.Settle()

	h.surface.Type("id:launcher-query", "界面互动")
	h.surface.WaitFor("role:option 界面夹具插件", 3*time.Second)
	h.surface.Press("id:launcher-results >> role:option 界面夹具插件")
	h.surface.WaitFor("id:plugin-ui-value", 5*time.Second)
	if got := h.surface.Find("id:plugin-ui-value").Text; got != "0" {
		t.Fatalf("plugin initial value = %q", got)
	}
	if h.surface.Exists("id:plugin-runtime-error") {
		t.Fatal("installed UI bundle failed to run")
	}
	h.surface.Press("id:plugin-ui-add")
	h.app.WaitUntil(3*time.Second, func() bool {
		return h.surface.Find("id:plugin-ui-value").Text == "1"
	})
	h.surface.Key("Escape")
	h.surface.WaitFor("id:launcher-query", time.Second)
}

// writeUIPluginInstallation 只在隔离测试根写入已启用记录与编译后的自制入口。
func writeUIPluginInstallation(t *testing.T, root string, record catalog.Record, entry string) {
	t.Helper()
	metadata, err := catalog.Encode(record)
	if err != nil {
		t.Fatal(err)
	}
	manifestData, err := json.Marshal(record.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, filepath.FromSlash(record.Directory))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		path string
		data []byte
	}{
		{path: filepath.Join(root, record.Manifest.ID, "current.json"), data: metadata},
		{path: filepath.Join(dir, "manifest.json"), data: manifestData},
		{path: filepath.Join(dir, record.Manifest.Entry), data: []byte(entry)},
	} {
		if err := os.WriteFile(file.path, file.data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

//go:build integration

package app

import (
	"context"
	"errors"
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

// 自制原生 TSX 同时提供正文输入和标题栏搜索，避免用假会话证明桥接可用。
const titleSearchPluginFixture = `import { mount, signal, Text, View, host } from "nsgo";
import { Input } from "nsgo/base";
import { Button } from "nsgo/ui";
const query = signal(""), submitted = signal(""), ready = signal("waiting"), body = signal("");
host.on("titleSearch.query", value => query.set(value.query));
host.on("titleSearch.submit", value => submitted.set(value.query));
mount(() => <View class="gap-4 p-5">
  <Text testID="plugin-ui-value">{ready}</Text>
  <Text class="text-xl font-semibold">标题栏搜索测试</Text>
  <Input testID="plugin-body-input" value={body()} onChange={({value}) => body.set(value)} placeholder="插件正文独立输入" />
  <Text testID="plugin-search-query">{query}</Text>
  <Text testID="plugin-search-submit">{submitted}</Text>
  <Button testID="plugin-search-configure" text="切换插件页面" onPress={() => host.call("titleSearch.configure", {version:1, placeholder:"搜索另一插件页…"})} />
  <Button testID="plugin-search-set" text="程序设置搜索" onPress={() => host.call("titleSearch.setText", {version:1, text:"program"})} />
</View>);
(async () => {
  await host.call("titleSearch.configure", {version:1, placeholder:"搜索插件内容…"});
  ready.set("ready");
})();`

// TestPluginRunnerTitleSearchSurvivesDetach 验证正式外壳、已安装读取、TSX Host
// 与原生 Input 的完整链路；分离不重新执行插件，结束只释放当前窗口会话。
func TestPluginRunnerTitleSearchSurvivesDetach(t *testing.T) {
	requireWindowsStore(t)
	code, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(titleSearchPluginFixture)}}, "main.tsx")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	record := pluginSearchRecord(t, runnerTestID, true)
	writeUIPluginInstallation(t, root, record, code)
	store, err := install.OpenStore(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	h := startDetachHarnessWithSettings(t, func(_ *core.Scope, host *launcherHost) {
		host.app.pluginSessions = func(ctx context.Context, id, transactionID string) (pluginSession, error) {
			return pluginruntime.New(ctx, store, id, transactionID, pluginruntime.Options{
				ManifestBytes: 64 << 10, BundleBytes: 4 << 20,
				Storage: store,
			})
		}
		// 安装/下载不在这个测试中启用；显示市场入口不触发实际外网。
		host.settings.Market.State = func() settingsview.MarketState { return settingsview.MarketState{Entries: []market.Entry{}} }
	})
	var runner *pluginRunner
	var firstSession *pluginruntime.Session
	var firstSearch *titlesearch.Search
	h.app.Post(func() {
		if err := h.host.openPlugin(runnerTestID); err != nil {
			t.Error(err)
		}
		runner = h.host.current.runner
	})
	h.app.Settle()
	surface := windowSurfaces(h.app)[0]
	surface.WaitFor("text:ready", 5*time.Second)
	surface.WaitFor("id:plugin-title-search", time.Second)
	if got := len(surface.Query("id:plugin-title-search")); got != 1 {
		t.Fatalf("分离前插件标题搜索框数量 = %d，期望 1", got)
	}
	if bounds := surface.Find("id:plugin-body-input").Bounds(); bounds.Size.Width <= 0 || bounds.Size.Height <= 0 {
		t.Fatalf("分离前插件正文没有布局尺寸：%v", bounds)
	}
	h.app.Post(func() {
		firstSession = runner.session.(*pluginruntime.Session)
		firstSearch = runner.titleSearch
	})
	h.app.Settle()
	surface.Type("id:plugin-title-search", "alpha")
	surface.Submit("id:plugin-title-search")
	surface.WaitUntil(time.Second, func() bool { return surface.Find("id:plugin-search-query").Text == "alpha" })
	if surface.Find("id:plugin-search-submit").Text != "alpha" {
		t.Fatal("插件未收到明确提交的查询")
	}
	if surface.Find("id:plugin-body-input").Text != "" {
		t.Fatal("标题栏编辑改变了插件正文输入")
	}
	inputID := surface.Find("id:plugin-title-search").ID
	surface.Select("id:plugin-title-search", 1, 3)
	selection := surface.Find("id:plugin-title-search").Selection
	windowID := surface.Config().ID
	if nsgotest.Target() != "" {
		surface.Screenshot("title-search/plugin-embedded")
	}

	surface.Key("ctrl+d")
	surface.WaitFor("id:plugin-detached-header", time.Second)
	if got := len(surface.Query("id:plugin-title-search")); got != 1 {
		t.Fatalf("分离后插件标题搜索框数量 = %d，期望 1", got)
	}
	if bounds := surface.Find("id:plugin-body-input").Bounds(); bounds.Size.Width <= 0 || bounds.Size.Height <= 0 {
		t.Fatalf("分离后插件正文没有布局尺寸：%v", bounds)
	}
	current := surface.Find("id:plugin-title-search")
	if surface.Config().ID != windowID || current.ID != inputID || current.Text != "alpha" || current.Selection != selection {
		t.Fatalf("原地分离丢失窗口或输入状态：input=%+v", current)
	}
	if nsgotest.Target() != "" {
		surface.Screenshot("title-search/plugin-detached")
	}
	surface.Press("id:plugin-detached-header-pin")
	if label := surface.Find("id:plugin-detached-header-pin").Props.Label; label != "取消置顶" {
		t.Fatalf("插件置顶按钮标签 = %q", label)
	}
	if label := surface.Find("id:plugin-detached-header-pin").Props.Label; label == "" {
		t.Fatal("置顶状态标签为空")
	}
	surface.Press("id:plugin-detached-header-pin")
	if label := surface.Find("id:plugin-detached-header-pin").Props.Label; label != "置顶窗口" {
		t.Fatalf("插件取消置顶后的标签 = %q", label)
	}
	if label := surface.Find("id:plugin-detached-header-pin").Props.Label; label == "" {
		t.Fatalf("插件取消置顶状态 = %q", label)
	}
	surface.Resize(760, 480)
	h.app.Post(func() {
		if err := settingsview.SaveWindowMaterial(h.host.cx, desktop.WindowMaterialMica); err != nil {
			t.Error(err)
		}
	})
	h.app.Settle()
	if current := surface.Find("id:plugin-title-search"); current.ID != inputID || current.Text != "alpha" {
		t.Fatal("窗口尺寸或材质变化重建了标题栏输入")
	}
	if firstSession.State().Phase != pluginruntime.PhaseRunning {
		t.Fatal("分离或材质改变结束了真实插件会话")
	}
	surface.Type("id:plugin-body-input", "body")
	surface.Press("id:plugin-search-configure")
	if surface.Find("id:plugin-title-search").ID != inputID || surface.Find("id:plugin-title-search").Text != "alpha" {
		t.Fatal("插件切页配置清空或重建了标题栏输入")
	}
	surface.Press("id:plugin-search-set")
	surface.WaitUntil(time.Second, func() bool { return surface.Find("id:plugin-title-search").Text == "program" })
	if surface.Find("id:plugin-search-query").Text != "alpha" || surface.Find("id:plugin-search-submit").Text != "alpha" {
		t.Fatal("程序设置搜索伪造了用户查询或提交事件")
	}

	// 下一次唤起的新启动器与原独立插件互不影响。
	h.app.Post(h.host.focus)
	h.app.Settle()
	if len(windowSurfaces(h.app)) != 2 {
		t.Fatal("分离后没有按需创建独立的新启动器")
	}
	surface.Key("ctrl+q")
	h.app.WaitUntil(time.Second, func() bool { return firstSession.State().Phase == pluginruntime.PhaseClosed })
	if !firstSearch.Closed() || h.app.Quits != 0 || len(windowSurfaces(h.app)) != 1 {
		t.Fatal("结束独立插件没有释放当前搜索，或影响了新启动器")
	}
	var secondSearch *titlesearch.Search
	var secondSession *pluginruntime.Session
	h.app.Post(func() {
		if err := h.host.openPlugin(runnerTestID); err != nil {
			t.Error(err)
		}
		runner = h.host.current.runner
	})
	h.app.Settle()
	fresh := windowSurfaces(h.app)[0]
	fresh.WaitFor("text:ready", 5*time.Second)
	fresh.WaitFor("id:plugin-title-search", time.Second)
	var oldErr error
	h.app.Post(func() {
		secondSearch = runner.titleSearch
		secondSession = runner.session.(*pluginruntime.Session)
		oldErr = firstSearch.SetText("stale")
	})
	h.app.Settle()
	if firstSearch == secondSearch || firstSession.Identity().InstanceID == secondSession.Identity().InstanceID ||
		!errors.Is(oldErr, titlesearch.ErrClosed) || fresh.Find("id:plugin-title-search").Text != "" {
		t.Fatal("新运行复用了旧搜索/会话，或接受了旧实例写入")
	}
	fresh.Key("Escape")
	fresh.WaitFor("id:launcher-query", time.Second)
	h.app.WaitUntil(time.Second, func() bool { return secondSession.State().Phase == pluginruntime.PhaseClosed })
	if !secondSearch.Closed() {
		t.Fatal("内嵌插件返回搜索后未释放其标题栏")
	}
}

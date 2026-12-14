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

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/market"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

const timerPluginFixture = `
import { mount, signal, Text, View } from "nsgo";
const ticks = signal(0), result = signal("waiting"), frames = signal(0);
const interval = setInterval((step) => ticks.set(ticks() + step), 1000, 1);
setTimeout((value) => result.set(value), 1500, "done");
const canceled = setTimeout(() => result.set("canceled"), 1600);
function frame() { frames.set(frames() + 1); requestAnimationFrame(frame); }
if (animate) requestAnimationFrame(frame);
mount(() => <View>
  <Text testID="ticks">{String(ticks())}</Text>
  <Text testID="frames">{String(frames())}</Text>
  <Text testID="result">{result}</Text>
  <Text testID="clear" onPress={() => { clearInterval(interval); clearTimeout(canceled); }}>取消</Text>
</View>);`

func newTimerSession(test *testing.T, declared, granted bool) *pluginruntime.Session {
	test.Helper()
	// 原生测试等待绘制稳定，连续动画只在能逐帧推进的无头用例中启用。
	source := "const animate = false;\n" + timerPluginFixture
	if nsgotest.Target() == "" {
		source = "const animate = true;\n" + timerPluginFixture
	}
	code, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(source)}}, "main.tsx")
	if err != nil {
		test.Fatal(err)
	}
	root := test.TempDir()
	record := pluginSearchRecord(test, runnerTestID, true)
	if declared {
		record.Manifest.Capabilities = []string{capability.BackgroundRunning}
	}
	writeUIPluginInstallation(test, root, record, code)
	store, err := install.OpenStore(test.Context(), root)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() {
		if err := store.Close(); err != nil {
			test.Error(err)
		}
	})
	// nil 沿用安装授权，撤销后需要显式传入空集合。
	options := pluginruntime.Options{ManifestBytes: 64 << 10, BundleBytes: 4 << 20, GrantedCapabilities: []string{}}
	if granted {
		options.GrantedCapabilities = []string{capability.BackgroundRunning}
	}
	session, err := pluginruntime.New(test.Context(), store, runnerTestID, record.TransactionID, options)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(session.Close)
	return session
}

// 模拟真实面板可见性，运行从安装目录读取的 TSX，并用同一图时钟核对恢复期限。
func TestPluginRunnerEmbeddedTimers(t *testing.T) {
	requireWindowsStore(t)
	if nsgotest.Target() != "" {
		t.Skip("使用合成可见性和手动时钟")
	}
	for _, scenario := range []struct {
		name              string
		declared, granted bool
		hideBeforeMount   bool
	}{
		{name: "未声明", granted: true},
		{name: "已撤销", declared: true},
		{name: "加载时隐藏", hideBeforeMount: true},
		{name: "已授权", declared: true, granted: true},
	} {
		t.Run(scenario.name, func(test *testing.T) {
			session := newTimerSession(test, scenario.declared, scenario.granted)
			const recovery = 20 * time.Second
			harness := startRunnerHarness(test, recovery, nil)
			harness.open(test)
			if scenario.hideBeforeMount {
				harness.setVisible(test, false)
			}
			harness.sessions <- session
			harness.surface.WaitFor("id:ticks", 3*time.Second)
			read := func(id string) string { return harness.surface.Find("id:" + id).Text }
			if !scenario.hideBeforeMount {
				harness.app.Advance(400 * time.Millisecond)
				harness.setVisible(test, false)
			}
			frames := read("frames")
			harness.app.Advance(3 * time.Second)
			if scenario.declared && scenario.granted {
				if read("ticks") == "0" || read("result") != "canceled" {
					test.Fatalf("授权后未继续调度，计数 %s，结果 %s", read("ticks"), read("result"))
				}
			} else {
				if read("ticks") != "0" || read("result") != "waiting" || read("frames") != frames {
					test.Fatalf("隐藏时发生调度，计数 %s，结果 %s，帧 %s → %s", read("ticks"), read("result"), frames, read("frames"))
				}
				harness.setVisible(test, true)
				if scenario.hideBeforeMount {
					harness.app.Advance(400 * time.Millisecond)
				}
				harness.app.Advance(350 * time.Millisecond)
				if read("ticks") != "0" || read("frames") == frames {
					test.Fatal("恢复时补跑了定时器或动画帧未恢复")
				}
				harness.app.Advance(450 * time.Millisecond)
				if read("ticks") != "1" || read("result") != "waiting" {
					test.Fatal("恢复后未按剩余延迟运行")
				}
				harness.surface.Press("id:clear")
				harness.app.Advance(2 * time.Second)
				if read("ticks") != "1" || read("result") != "done" {
					test.Fatal("恢复后定时器原句柄或回调参数丢失")
				}
				harness.setVisible(test, false)
			}
			harness.app.Advance(recovery + time.Second)
			harness.surface.WaitFor("id:launcher-query", time.Second)
			harness.app.WaitUntil(time.Second, func() bool { return session.State().Phase == pluginruntime.PhaseClosed })
		})
	}
}

// 两个实例先后使用同一个原生面板，只有第二个获得后台权限。时间由 NSGo 测试时钟推进。
func TestNativePluginRunnerEmbeddedTimers(test *testing.T) {
	if nsgotest.Target() != "windows" {
		test.Skip("需要 Windows 原生面板的可见性通知")
	}
	const recovery = 10 * time.Second
	ordinary := newTimerSession(test, true, false)
	background := newTimerSession(test, true, true)
	harness := startNativeRunnerHarness(test, recovery)
	// 原生窗口由测试显式隐藏，推进时钟时不因测试进程未获前台而额外触发隐藏。
	harness.app.Post(func() {
		harness.panel.foreground = func() bool { return true }
		harness.panel.watchFocus()
	})
	harness.app.Settle()
	open := func(session *pluginruntime.Session) {
		test.Helper()
		harness.sessions <- session
		harness.open(test)
		harness.surface.WaitFor("id:ticks", 3*time.Second)
	}
	check := func(ticks, result string) {
		test.Helper()
		if got := harness.surface.Find("id:ticks").Text; got != ticks {
			test.Fatalf("周期计数 = %s，期望 %s", got, ticks)
		}
		if got := harness.surface.Find("id:result").Text; got != result {
			test.Fatalf("单次回调结果 = %s，期望 %s", got, result)
		}
	}

	open(ordinary)
	for range 2 {
		harness.app.Advance(350 * time.Millisecond)
		harness.hide(test)
		harness.app.Advance(3 * time.Second)
		harness.show(test)
		check("0", "waiting")
	}
	harness.app.Advance(450 * time.Millisecond)
	check("1", "waiting")
	harness.surface.Press("id:clear")
	harness.app.Advance(2 * time.Second)
	check("1", "done")
	harness.surface.Key("Escape")
	harness.surface.WaitFor("id:launcher-query", time.Second)
	harness.app.WaitUntil(time.Second, func() bool { return ordinary.State().Phase == pluginruntime.PhaseClosed })

	open(background)
	harness.hide(test)
	harness.app.Advance(2500 * time.Millisecond)
	harness.show(test)
	check("2", "canceled")
	harness.hide(test)
	harness.app.FastForward(recovery + time.Second)
	harness.app.WaitUntil(time.Second, func() bool { return background.State().Phase == pluginruntime.PhaseClosed })
	harness.show(test)
	harness.surface.WaitFor("id:launcher-query", time.Second)
}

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

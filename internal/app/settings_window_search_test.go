package app

import (
	"errors"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

// TestSettingsDetachPreservesTitleSearch 走生产分离链：跨 Tree 只保留查询值，
// 新原生输入继续过滤列表；旧搜索关闭后不能影响新窗口。
func TestSettingsDetachPreservesTitleSearch(t *testing.T) {
	first := pluginSearchRecord(t, "dev.fixture.clock", true)
	first.Manifest.Name = "时钟工具"
	first.Manifest.Category = "效率工具"
	second := pluginSearchRecord(t, "dev.fixture.format", true)
	second.Manifest.Name = "格式工具"
	second.Manifest.Category = "开发工具"
	h := startDetachHarnessWithSettings(t, func(cx *core.Scope, host *launcherHost) {
		host.settings.Section = core.NewSignal(cx, settingsview.SectionPlugins)
		host.settings.Plugins.State = func() installflow.State {
			return installflow.State{Phase: installflow.Idle, Records: []catalog.Record{first, second}}
		}
	})
	panel := windowSurfaces(h.app)[0]
	panel.Press("id:launcher-brand")
	panel.WaitFor("id:settings-title-search", time.Second)
	panel.Type("id:settings-title-search", "时钟")
	panel.WaitUntil(time.Second, func() bool { return !panel.Exists("id:plugin-record-" + second.Manifest.ID) })
	if !panel.Exists("id:plugin-record-"+first.Manifest.ID) || panel.Exists("id:plugin-record-"+second.Manifest.ID) {
		t.Fatal("分离前查询没有过滤已安装列表")
	}
	var oldSearch *titlesearch.Search
	h.app.Post(func() { oldSearch = h.host.settingsSession.options.TitleSearch })
	h.app.Settle()

	panel.Key("ctrl+d")
	window := h.app.Surface("title:" + settingsview.Title)
	window.WaitFor("id:settings-title-search", time.Second)
	if got := len(window.Query("id:settings-title-search")); got != 1 {
		t.Fatalf("分离后标题搜索框数量 = %d，期望 1", got)
	}
	if bounds := window.Find("id:plugin-list").Bounds(); bounds.Size.Width <= 0 || bounds.Size.Height <= 0 {
		t.Fatalf("分离后设置正文没有布局尺寸：%v", bounds)
	}
	if input := window.Find("id:settings-title-search"); input.Text != "时钟" {
		t.Fatalf("分离后标题栏输入 = %q，期望保留查询", input.Text)
	}
	if !window.Exists("id:plugin-record-"+first.Manifest.ID) || window.Exists("id:plugin-record-"+second.Manifest.ID) {
		t.Fatal("分离后查询值或列表过滤丢失")
	}
	window.Find("id:settings-detached-header-tools")
	window.Press("id:settings-detached-header-pin")
	if label := window.Find("id:settings-detached-header-pin").Props.Label; label != "取消置顶" {
		t.Fatalf("设置置顶按钮标签 = %q", label)
	}
	window.Press("id:settings-detached-header-pin")
	if label := window.Find("id:settings-detached-header-pin").Props.Label; label != "置顶窗口" {
		t.Fatalf("设置取消置顶后的标签 = %q", label)
	}
	var newSearch *titlesearch.Search
	var oldErr error
	h.app.Post(func() {
		newSearch = h.host.settingsSession.options.TitleSearch
		oldErr = oldSearch.SetText("过期输入")
	})
	h.app.Settle()
	if oldSearch == newSearch || !oldSearch.Closed() || !errors.Is(oldErr, titlesearch.ErrClosed) {
		t.Fatalf("跨窗应建立独立搜索并关闭旧实例：same=%v，oldError=%v", oldSearch == newSearch, oldErr)
	}
	window.Press("id:settings-title-search")
	window.Type("id:settings-title-search", "工具")
	if window.Find("id:settings-title-search").Text != "时钟工具" {
		t.Fatal("新窗口原生输入不能继续编辑")
	}
	window.Press("id:app-settings-nav-about")
	if window.Exists("id:settings-title-search") {
		t.Fatal("关于页不应显示搜索框")
	}
	window.Press("id:app-settings-nav-plugins")
	if window.Find("id:settings-title-search").Text != "" {
		t.Fatal("切回插件列表应清空上一页查询")
	}
	if !window.Close() {
		t.Fatal("独立设置窗口未关闭")
	}
	if !newSearch.Closed() || h.host.settingsSession != nil || h.app.Quits != 0 {
		t.Fatal("关闭设置未释放本次搜索，或误退出了宿主")
	}
}

package settings

import (
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// TestTitleSearchPageAndQuery 验证标题栏搜索按页面显示、输入与页面切换清空。
func TestTitleSearchPageAndQuery(t *testing.T) {
	var search *TitleSearch
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		search = NewTitleSearch(cx)
		openSettingsTestContent(t, cx, func(view *core.Scope) core.Node {
			return core.View{
				Style:    core.Style{Direction: core.Column},
				Children: []core.Node{search.Node(view)},
			}
		})
	}, testDesktopEnvironment())
	surface := settingsTestSurface(t, app)
	if surface.Exists("id:settings-title-search") {
		t.Fatal("默认页面不应显示标题栏搜索")
	}

	app.Post(func() { search.SetPage("搜索插件市场…", true) })
	app.Settle()
	surface.Find("id:settings-title-search")
	if !surface.Exists("text:/搜索插件市场/") {
		t.Fatal("标题栏搜索缺少市场占位符")
	}
	surface.Type("id:settings-title-search", "alpha")
	var query string
	app.Post(func() { query = search.Query() })
	app.Settle()
	if query != "alpha" {
		t.Fatalf("Query() = %q，期望 alpha", query)
	}

	app.Post(func() { search.SetPage("搜索已安装插件…", true) })
	app.Settle()
	app.Post(func() { query = search.Query() })
	app.Settle()
	if query != "" {
		t.Fatalf("页面切换后仍保留旧查询：%q", query)
	}
	if !surface.Exists("text:/搜索已安装插件/") {
		t.Fatal("标题栏搜索缺少已安装插件占位符")
	}

	app.Post(func() { search.SetPage("", false) })
	app.Settle()
	if surface.Exists("id:settings-title-search") {
		t.Fatal("离开可搜索页面后仍显示标题栏搜索")
	}
}

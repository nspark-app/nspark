package launcher_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	_ "github.com/nsgo-dev/nsgo" // 链接 NSGo 的原生测试宿主。
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
)

const (
	queryField    = "id:launcher-query"
	resultList    = "id:launcher-results"
	resultOptions = resultList + " >> role:option"
	emptyState    = "id:launcher-empty"
	openError     = "id:launcher-error"
)

// TestMain 将原生目标的测试交给 NSGo 测试宿主；普通 go test 仍使用无头模式。
func TestMain(m *testing.M) { nsgotest.Main(m) }

func TestViewFiltersAndResetsSelection(t *testing.T) {
	app := startView(t, launcher.Options{Entries: toolEntries})
	if !app.Exists(emptyState + " >> text:暂无最近使用") {
		t.Fatal("the initial view should show an empty recent list")
	}
	if !app.Find(queryField).Focused {
		t.Fatal("the search field should take focus on mount")
	}

	app.Type(queryField, "tool")
	requireOptions(t, app, "Tool Alpha", "Tool Atlas", "Tool Beta")
	requireSelected(t, app, "Tool Alpha")

	app.Key("Down")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Left")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Right")
	requireSelected(t, app, "Tool Atlas")

	// 原选中项仍匹配细化后的查询，验证回到首项并非因为旧选中项消失。
	app.Type(queryField, " a")
	requireOptions(t, app, "Tool Alpha", "Tool Atlas")
	requireSelected(t, app, "Tool Alpha")
}

func TestViewKeyboardNavigationWraps(t *testing.T) {
	for _, keys := range []struct {
		name, next, previous string
	}{
		{name: "arrows", next: "Down", previous: "Up"},
		{name: "tab", next: "Tab", previous: "Shift+Tab"},
	} {
		t.Run(keys.name, func(t *testing.T) {
			app := startView(t, launcher.Options{Entries: toolEntries})
			app.Type(queryField, "tool")
			requireSelected(t, app, "Tool Alpha")

			app.Key(keys.previous)
			requireSelected(t, app, "Tool Beta")
			app.Key(keys.next)
			requireSelected(t, app, "Tool Alpha")

			app.Key(keys.next)
			requireSelected(t, app, "Tool Atlas")
			app.Key(keys.previous)
			requireSelected(t, app, "Tool Alpha")
		})
	}
}

func TestViewKeepsKeyboardSelectionWhenIndexArrives(t *testing.T) {
	var source *core.Signal[[]search.Entry]
	var opened []string
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		source = core.NewSignalFunc(cx, toolEntries(), nil)
		return launcher.View(cx, launcher.Options{
			Entries: source.Get,
			Open: func(entry search.Entry) error {
				opened = append(opened, entry.ID)
				return nil
			},
		})
	}, nsgotest.Size(800, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
	}))
	app.Type(queryField, "tool")
	app.Key("Down")
	requireSelected(t, app, "Tool Atlas")

	// 新的精确匹配会改变顺序，但不能让 Enter 打开另一条结果。
	app.Post(func() {
		source.Set(append(toolEntries(), search.Entry{ID: "tool", Title: "Tool"}))
	})
	app.WaitUntil(time.Second, func() bool { return len(app.Query(resultOptions)) == 4 })
	requireOptions(t, app, "Tool", "Tool Alpha", "Tool Atlas", "Tool Beta")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Enter")
	if !slices.Equal(opened, []string{"atlas"}) {
		t.Fatalf("Open calls after the index update = %q, want [atlas]", opened)
	}
}

func TestViewOpensSelectionAndShowsRecent(t *testing.T) {
	var opened []string
	hidden := 0
	app := startView(t, launcher.Options{
		Entries: toolEntries,
		Open: func(entry search.Entry) error {
			opened = append(opened, entry.ID)
			return nil
		},
		Hide: func() { hidden++ },
	})

	app.Type(queryField, "tool")
	app.Key("Down")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Enter")
	if !slices.Equal(opened, []string{"atlas"}) {
		t.Fatalf("Open calls after Enter = %q, want [atlas]", opened)
	}

	// 点击未选中的结果，确保鼠标打开的是点击项，而不是键盘选中项。
	app.Press(resultOptions + " Tool Alpha")
	if !slices.Equal(opened, []string{"atlas", "alpha"}) {
		t.Fatalf("Open calls after pressing Tool Alpha = %q, want [atlas alpha]", opened)
	}

	app.Key("Escape")
	if got := app.Find(queryField).Text; got != "" || hidden != 0 {
		t.Fatalf("Escape with a query left text %q and called Hide %d times, want empty text and no calls", got, hidden)
	}
	if got := app.Find(resultList).Props.Label; got != "最近使用" {
		t.Fatalf("list label after clearing the query = %q, want 最近使用", got)
	}
	requireOptions(t, app, "Tool Alpha", "Tool Atlas")
	requireSelected(t, app, "Tool Alpha")

	// 再打开较早的记录，验证它移到首位且列表没有重复项。
	app.Press(resultOptions + " Tool Atlas")
	if !slices.Equal(opened, []string{"atlas", "alpha", "atlas"}) {
		t.Fatalf("Open calls after pressing Tool Atlas = %q, want [atlas alpha atlas]", opened)
	}
	requireOptions(t, app, "Tool Atlas", "Tool Alpha")

	app.Key("Escape")
	if hidden != 1 {
		t.Fatalf("Hide calls after Escape on an empty query = %d, want 1", hidden)
	}
}

func TestViewEscapeClearsWhitespaceBeforeHiding(t *testing.T) {
	hidden := 0
	app := startView(t, launcher.Options{Hide: func() { hidden++ }})
	app.Type(queryField, "  ")
	if got := app.Find(queryField).Text; got != "  " {
		t.Fatalf("query before Escape = %q, want two spaces", got)
	}

	app.Key("Escape")
	if got := app.Find(queryField).Text; got != "" || hidden != 0 {
		t.Fatalf("first Escape left text %q and called Hide %d times, want empty text and no calls", got, hidden)
	}
	app.Key("Escape")
	if hidden != 1 {
		t.Fatalf("Hide calls after the second Escape = %d, want 1", hidden)
	}
}

func TestViewOpenFailureDoesNotAddRecent(t *testing.T) {
	const target = `C:\fixtures\private-launch-target.exe`
	var calls int
	app := startView(t, launcher.Options{
		Entries: func() []search.Entry {
			return []search.Entry{{ID: "missing", Title: "Missing Tool", Target: target}}
		},
		Open: func(search.Entry) error {
			calls++
			return errors.New("cannot open " + target)
		},
	})

	app.Type(queryField, "missing")
	app.Key("Enter")
	if calls != 1 {
		t.Fatalf("Open calls for a failing entry = %d, want 1", calls)
	}
	app.Find(openError + ` >> text:"打开失败，请稍后重试"`)
	if app.Exists("text:private-launch-target.exe") {
		t.Fatal("the open error should not expose the target path")
	}

	app.Type(queryField, "z")
	if app.Exists(openError) || app.Exists(resultList) || !app.Exists(emptyState+" >> text:未找到匹配结果") {
		t.Fatalf("a query with no matches should show only the search empty state:\n%s", app.Dump())
	}
	app.Key("Enter")
	if calls != 1 {
		t.Fatalf("Open calls after Enter with no results = %d, want 1", calls)
	}

	app.Key("Escape")
	if app.Exists(resultList) || !app.Exists(emptyState+" >> text:暂无最近使用") {
		t.Fatalf("the failed entry should not appear in recent items:\n%s", app.Dump())
	}
}

func startView(t *testing.T, opts launcher.Options) *nsgotest.App {
	t.Helper()
	// 同一组用例可无头运行，也可由 NSGo 挂载到 Windows 原生测试窗口。
	return nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return launcher.View(cx, opts)
	}, nsgotest.Size(800, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
	}))
}

func toolEntries() []search.Entry {
	return []search.Entry{
		{ID: "alpha", Title: "Tool Alpha"},
		{ID: "atlas", Title: "Tool Atlas", Kind: search.Setting},
		{ID: "beta", Title: "Tool Beta"},
	}
}

func requireOptions(t *testing.T, app *nsgotest.App, want ...string) {
	t.Helper()
	var got []string
	for _, row := range app.Query(resultOptions) {
		got = append(got, row.Props.Label)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("visible options = %q, want %q", got, want)
	}
}

func requireSelected(t *testing.T, app *nsgotest.App, want string) {
	t.Helper()
	var got []string
	for _, row := range app.Query(resultOptions) {
		if row.Props.Selected {
			got = append(got, row.Props.Label)
		}
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("selected options = %q, want only %q", got, want)
	}
}

//go:build integration

package runtime

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/bundler"
	_ "github.com/nsgo-dev/nsgo/tsx/ui"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

func TestFindPluginNativeInteractions(t *testing.T) {
	project := os.Getenv("NSPARK_FIND_PROJECT")
	if project == "" {
		t.Skip("set NSPARK_FIND_PROJECT to test the external find plugin")
	}
	source, err := bundler.Compile(os.DirFS(project), "src/main.tsx")
	if err != nil {
		t.Fatal(err)
	}
	bridge := core.NewHost()
	bridge.Handle("plugin.entry", func(call *core.HostCall) { call.Resolve(map[string]any{"code": "find"}) })
	bridge.Handle("titleSearch.configure", func(call *core.HostCall) {
		call.Reject(&core.Error{Code: "unavailable", Message: "test fallback search"})
	})
	bridge.Handle("titleSearch.setText", func(call *core.HostCall) { call.Resolve(nil) })
	storage := make(map[string]string)
	bridge.Handle("plugin.storage.getItem", func(call *core.HostCall) {
		encoded, _ := json.Marshal(call.Data)
		var request struct {
			Key string `json:"key"`
		}
		_ = json.Unmarshal(encoded, &request)
		value, found := storage[request.Key]
		call.Resolve(map[string]any{"found": found, "value": value})
	})
	bridge.Handle("plugin.storage.setItem", func(call *core.HostCall) {
		encoded, _ := json.Marshal(call.Data)
		var request struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}
		_ = json.Unmarshal(encoded, &request)
		storage[request.Key] = request.Value
		call.Resolve(nil)
	})
	actions := make(chan string, 20)
	dynamicResults := make(chan []map[string]any, 1)
	bridge.Handle("plugin.search.results", func(call *core.HostCall) {
		encoded, _ := json.Marshal(call.Data)
		var response struct {
			Version   int              `json:"version"`
			RequestID string           `json:"requestId"`
			Results   []map[string]any `json:"results"`
		}
		if err := json.Unmarshal(encoded, &response); err != nil {
			t.Error(err)
			return
		}
		if response.Version != 1 || response.RequestID != "find-query" {
			t.Errorf("dynamic result request = %+v", response)
		}
		dynamicResults <- response.Results
		call.Resolve(map[string]any{"version": 1, "accepted": true})
	})
	bridge.Handle("process.query", func(call *core.HostCall) {
		encoded, _ := json.Marshal(call.Data)
		var request struct {
			Args []string `json:"args"`
		}
		if err := json.Unmarshal(encoded, &request); err != nil {
			t.Error(err)
			return
		}
		var input struct {
			Operation string `json:"operation"`
			Query     string `json:"query"`
		}
		if err := json.Unmarshal([]byte(request.Args[0]), &input); err != nil {
			t.Error(err)
			return
		}
		var result any
		switch input.Operation {
		case "status":
			result = map[string]any{"running": true, "ready": true, "supported": true, "version": "1.5.0"}
		case "search":
			result = map[string]any{"total": 2, "list": []map[string]any{
				{"filename": "first.txt", "path": `C:\fixtures`, "ext": "txt", "size": 20, "dateModified": "2026-12-12 12:00:00"},
				{"filename": "second.txt", "path": `C:\fixtures`, "ext": "txt", "size": 30, "dateModified": "2026-12-11 12:00:00"},
			}}
		case "preview":
			result = map[string]any{"kind": "text", "content": "预览正文", "encoding": "UTF-8", "size": 20}
		default:
			actions <- input.Operation
		}
		output, _ := json.Marshal(result)
		call.Resolve(map[string]any{"version": 1, "stdout": string(output), "exitCode": 0})
	})
	windowOperations := make(chan string, 4)
	bridge.Handle("window.manage", func(call *core.HostCall) {
		encoded, _ := json.Marshal(call.Data)
		var request struct {
			Operation string `json:"operation"`
			WindowID  string `json:"windowId"`
		}
		_ = json.Unmarshal(encoded, &request)
		windowOperations <- request.WindowID + ":" + request.Operation
		call.Resolve(map[string]any{"version": 1, "windowId": request.WindowID, "closed": false})
	})
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		cx.ProvideHost(bridge)
		desktop.SetWindowMaterial(cx, desktop.WindowMaterialTabbed)
		return core.View{Style: core.Style{FlexGrow: 1}, StyleFunc: func() core.Style {
			if desktop.ShowsMaterial(cx) {
				return core.Style{Background: core.Transparent}
			}
			return core.Style{Background: cx.Palette().Background}
		}, Children: []core.Node{tsx.App("find-plugin", source)(cx)}}
	}, nsgotest.Size(800, 600), nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))
	app.WaitFor("id:result-0", 5*time.Second)
	if got := app.Find("id:result-total").Text; got != "共 2 条结果" {
		t.Fatalf("total = %q", got)
	}
	for _, width := range []core.Points{800, 640} {
		app.Resize(width, 600)
		toolbar := app.Find("id:find-toolbar").Bounds()
		for _, selector := range []string{"id:open-settings", "id:sort", "id:result-total", "id:preview-label", "id:preview-switch"} {
			bounds := app.Find(selector).Bounds()
			if math.Abs(float64(bounds.Origin.Y+bounds.Size.Height/2-toolbar.Origin.Y-toolbar.Size.Height/2)) > 1 ||
				bounds.Origin.Y < toolbar.Origin.Y || bounds.Origin.Y+bounds.Size.Height > toolbar.Origin.Y+toolbar.Size.Height {
				t.Fatalf("toolbar control %s does not align at width %v: control=%+v toolbar=%+v", selector, width, bounds, toolbar)
			}
		}
	}
	app.Resize(800, 600)
	for _, theme := range []struct {
		name string
		dark bool
	}{{name: "light"}, {name: "dark", dark: true}} {
		app.SetEnvironment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop, Dark: theme.dark})
		palette := core.DefaultTheme().Light
		if theme.dark {
			palette = core.DefaultTheme().Dark
		}
		foreground, _ := palette.Color("foreground")
		muted, _ := palette.Color("muted-foreground")
		if app.Find("id:preview-label").TextStyle.Color != foreground || app.Find("id:result-total").TextStyle.Color != muted {
			t.Fatal("toolbar text does not follow the foreground roles")
		}
		app.Press("id:sort")
		app.WaitFor("id:sort-option-1", time.Second)
		option := app.Find("id:sort-option-1")
		if option.TextStyle.Color != foreground {
			t.Fatal("sort option text did not follow the theme")
		}
		var glass *nsgotest.View
		for ancestor := option.Parent; ancestor != nil; ancestor = ancestor.Parent {
			if ancestor.Style.Effects != nil && len(ancestor.Style.Effects.BackdropFilters) > 0 {
				glass = ancestor
				break
			}
		}
		if glass == nil || glass.Style.Background&0xff == 0xff {
			t.Fatal("sort popup is missing its translucent backdrop")
		}
		app.Screenshot("find-plugin/sort-" + theme.name)
		app.Press("id:sort-option-1")
		app.WaitForGone("id:sort-option-1", time.Second)
		if app.Find("id:sort-label").Text != "按名称升序" {
			t.Fatal("sort selection did not update its trigger")
		}
		app.Press("id:open-settings")
		settingsView := app.Find("id:filter-settings")
		if settingsView.Style.Background&0xff == 0xff || settingsView.Style.Effects == nil || len(settingsView.Style.Effects.BackdropFilters) == 0 {
			t.Fatal("settings is missing its translucent backdrop")
		}
		app.Screenshot("find-plugin/settings-" + theme.name)
		app.Key("Escape")
		app.WaitForGone("id:filter-settings", time.Second)
	}
	app.SetEnvironment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop})
	if err := bridge.Send("plugin.search.query", map[string]any{
		"version": 1, "requestId": "find-query", "code": "oversearch", "type": "over", "query": "report",
	}); err != nil {
		t.Fatal(err)
	}
	app.Settle()
	select {
	case results := <-dynamicResults:
		if len(results) != 2 || results[0]["title"] != "first.txt" {
			t.Fatalf("dynamic results = %+v", results)
		}
	case <-time.After(time.Second):
		t.Fatal("dynamic search did not publish results")
	}
	app.Key("down")
	app.Key("right")
	app.WaitFor("id:context-menu", time.Second)
	app.Key("down")
	app.Key("enter")
	select {
	case action := <-actions:
		if action != "copy" {
			t.Fatalf("action = %q", action)
		}
	default:
		t.Fatal("keyboard context menu did not invoke copy")
	}
	app.Press("id:filter-pdf")
	app.Press("id:open-settings")
	app.WaitFor("id:filter-settings", time.Second)
	app.Press("text:添加")
	nameID := app.Find("id:filter-name").ID
	app.Type("id:filter-name", "自定义")
	if field := app.Find("id:filter-name"); field.ID != nameID || field.Text != "自定义" || !field.Focused {
		t.Fatalf("name field lost its value or focus while typing: id=%v text=%q focused=%v", field.ID, field.Text, field.Focused)
	}
	app.Key("Tab")
	if !app.Find("id:filter-rule").Focused {
		t.Fatal("Tab was consumed by a search shortcut in the editor")
	}
	app.Type("id:filter-rule", "ext:txt {query}")
	ruleID := app.Find("id:filter-rule").ID
	app.Select("id:filter-rule", 4, 7)
	if nsgotest.Target() == "" {
		app.Clipboard = "md"
		app.Key("mod+v")
	} else {
		app.Key("Backspace")
		app.Type("id:filter-rule", "md")
	}
	if field := app.Find("id:filter-rule"); field.ID != ruleID || field.Text != "ext:md {query}" || !field.Focused {
		t.Fatalf("rule field lost its selection while editing: text=%q focused=%v", field.Text, field.Focused)
	}
	app.Press("id:filter-feature")
	if app.Find("id:filter-name").ID != nameID || app.Find("id:filter-rule").ID != ruleID {
		t.Fatal("changing the feature switch remounted the editor")
	}
	app.Screenshot("find-plugin/filter-editor")
	app.Press("text:确定")
	app.WaitFor("text:自定义", time.Second)
	app.Screenshot("find-plugin/filter-settings")
	app.Press("id:filter-settings-save")
	app.WaitForGone("id:filter-settings", time.Second)
	app.WaitUntil(time.Second, func() bool { return strings.Contains(storage["settings"], "自定义") })
	app.Key("down")
	app.Key("up")
	app.Key("right")
	app.WaitFor("id:context-menu", time.Second)
	app.Key("Escape")
	app.WaitForGone("id:context-menu", time.Second)
	app.Press("id:result-0")
	app.Press("id:result-0")
	select {
	case action := <-actions:
		if action != "open" {
			t.Fatalf("open action = %q", action)
		}
	case <-time.After(time.Second):
		t.Fatal("double-click did not open the selected file")
	}
	select {
	case operation := <-windowOperations:
		if operation != "self:hide" {
			t.Fatalf("window operation = %q", operation)
		}
	case <-time.After(time.Second):
		t.Fatal("file action did not hide the search window")
	}
	app.Screenshot("find-plugin/search")
}

func TestFindPluginSandboxedSessionImportsRegisteredNativeModule(t *testing.T) {
	project := os.Getenv("NSPARK_FIND_PROJECT")
	if project == "" {
		t.Skip("set NSPARK_FIND_PROJECT to test the external find plugin")
	}
	source, err := bundler.Compile(os.DirFS(project), "src/main.tsx")
	if err != nil {
		t.Fatal(err)
	}
	store, record, _ := sessionFixture(t, source, func(record *catalog.Record) {
		record.Manifest.Singleton = true
		record.Manifest.Capabilities = []string{capability.Storage, capability.ProcessQuery}
	})
	options := sessionOptions()
	options.BundleBytes = 16 << 20
	options.Storage = store
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	}, nsgotest.Size(860, 640), nsgotest.Idiom(core.IdiomDesktop))
	app.WaitUntil(5*time.Second, func() bool {
		return app.Exists("id:find-app") || sessionDone(session)
	})
	state := session.State()
	if state.Phase != PhaseRunning || state.Err != nil {
		var runtimeErr error
		if session.view != nil {
			runtimeErr = session.view.Err()
		}
		t.Fatalf("find plugin session state = %+v, runtime error = %v", state, runtimeErr)
	}
	app.WaitFor("id:find-app", time.Second)
	app.Settle()
}

//go:build integration

package runtime

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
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
	searchOffsets := make(chan int, 64)
	longTotal := 2000
	if nsgotest.Target() != "" {
		longTotal = 200
	}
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
			Limit     int    `json:"limit"`
			Offset    int    `json:"offset"`
		}
		if err := json.Unmarshal([]byte(request.Args[0]), &input); err != nil {
			t.Error(err)
			return
		}
		var result any
		exitCode := 0
		switch input.Operation {
		case "status":
			result = map[string]any{"running": true, "ready": true, "supported": true, "version": "1.5.0"}
		case "search":
			if strings.Contains(input.Query, "pagination") {
				select {
				case searchOffsets <- input.Offset:
				default:
				}
				if strings.Contains(input.Query, "pagination-error") && input.Offset > 0 {
					exitCode = 1
				} else {
					total := 45
					if input.Query == "pagination-long" {
						total = longTotal
					}
					files := make([]map[string]any, 0, input.Limit)
					for index := input.Offset; index < input.Offset+input.Limit && index < total; index++ {
						fileIndex := index
						if input.Query == "pagination-overlap" && input.Offset > 0 {
							fileIndex -= 2
						}
						files = append(files, map[string]any{
							"filename": fmt.Sprintf("%s-%d.txt", input.Query, fileIndex), "path": `C:\fixtures`, "ext": "txt",
							"size": 20, "dateModified": "2026-12-12 12:00:00",
						})
					}
					result = map[string]any{"total": total, "list": files}
				}
			} else {
				result = map[string]any{"total": 2, "list": []map[string]any{
					{"filename": "first.txt", "path": `C:\fixtures`, "ext": "txt", "size": 20, "dateModified": "2026-12-12 12:00:00"},
					{"filename": "second.txt", "path": `C:\fixtures`, "ext": "txt", "size": 30, "dateModified": "2026-12-11 12:00:00"},
				}}
			}
		case "preview":
			result = map[string]any{"kind": "text", "content": "预览正文", "encoding": "UTF-8", "size": 20}
		default:
			actions <- input.Operation
		}
		output, _ := json.Marshal(result)
		call.Resolve(map[string]any{"version": 1, "stdout": string(output), "exitCode": exitCode})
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
	scrollResultsTo := func(offset core.Points) {
		t.Helper()
		if nsgotest.Target() == "" {
			app.ScrollTo("id:search-results", core.Point{Y: offset})
			app.Settle()
			return
		}
		scroll := app.Find("id:search-results")
		distance := min(max(offset, 0), max(scroll.Content.Height-scroll.Frame.Size.Height, 0)) - scroll.Offset.Y
		if math.Abs(float64(distance)) >= 1 {
			app.Scroll("id:search-results", distance)
		}
	}
	app.WaitFor("id:result-0", 5*time.Second)
	if got := app.Find("id:result-total").Text; got != "共 2 条结果" {
		t.Fatalf("total = %q", got)
	}
	if err := bridge.Send("titleSearch.query", map[string]any{"query": "pagination"}); err != nil {
		t.Fatal(err)
	}
	app.WaitUntil(time.Second, func() bool {
		return app.Find("id:result-total").Text == "共 45 条结果" &&
			app.Exists("id:result-0 >> text:pagination-0.txt")
	})
	select {
	case offset := <-searchOffsets:
		if offset != 0 {
			t.Fatalf("first page offset = %d, want 0", offset)
		}
	case <-time.After(time.Second):
		t.Fatal("first pagination page was not requested")
	}
	keptRow := app.FindMounted("id:result-10").ID
	scrollCommands := len(app.Find("id:search-results").Scrolls)
	app.Scroll("id:search-results", 1200)
	app.WaitUntil(time.Second, func() bool {
		return app.Exists("id:result-20") && app.Exists("text:pagination-20.txt")
	})
	if app.FindMounted("id:result-10").ID != keptRow {
		t.Error("appending a page remounted existing result rows")
	}
	if scroll := app.Find("id:search-results"); len(scroll.Scrolls) != scrollCommands || scroll.Offset.Y < 300 {
		t.Errorf("appending a page scrolled back to the selection: offset=%v commands=%d, previous commands=%d", scroll.Offset.Y, len(scroll.Scrolls), scrollCommands)
	}
	select {
	case offset := <-searchOffsets:
		if offset != 20 {
			t.Fatalf("next page offset = %d, want 20", offset)
		}
	case <-time.After(time.Second):
		t.Fatal("scrolling did not request the next page")
	}
	app.Scroll("id:search-results", -1200)
	app.WaitFor("id:result-0 >> text:pagination-0.txt", time.Second)
	select {
	case offset := <-searchOffsets:
		t.Fatalf("returning to loaded results requested offset %d", offset)
	default:
	}
	if err := bridge.Send("titleSearch.query", map[string]any{"query": "pagination-overlap"}); err != nil {
		t.Fatal(err)
	}
	app.WaitFor("id:result-0 >> text:pagination-overlap-0.txt", time.Second)
	for _, page := range []struct {
		offset int
		last   int
	}{{offset: 0, last: 19}, {offset: 20, last: 37}, {offset: 40, last: 42}} {
		if page.offset > 0 {
			app.Scroll("id:search-results", 1600)
			app.WaitUntil(time.Second, func() bool {
				return app.Find("id:search-results").Content.Height >= core.Points((page.last+1)*48)
			})
		}
		select {
		case offset := <-searchOffsets:
			if offset != page.offset {
				t.Fatalf("overlapping page offset = %d, want %d", offset, page.offset)
			}
		case <-time.After(time.Second):
			t.Fatalf("overlapping page at offset %d was not requested", page.offset)
		}
	}
	app.Scroll("id:search-results", 1600)
	if app.Exists("id:result-43") || app.Exists("id:load-more") {
		t.Fatal("overlapping pages created duplicates or kept paging past the backend total")
	}
	indexStep := 1
	if nsgotest.Target() != "" {
		indexStep = 21
	}
	for index := 42; index >= 0; index -= indexStep {
		scrollResultsTo(core.Points(index * 48))
		app.WaitFor(fmt.Sprintf("id:result-%d >> text:pagination-overlap-%d.txt", index, index), time.Second)
	}
	if err := bridge.Send("titleSearch.query", map[string]any{"query": "pagination-error"}); err != nil {
		t.Fatal(err)
	}
	app.WaitUntil(time.Second, func() bool {
		return app.Find("id:result-total").Text == "共 45 条结果" && app.Exists("id:result-0 >> text:pagination-error-0.txt")
	})
	select {
	case offset := <-searchOffsets:
		if offset != 0 {
			t.Fatalf("failed-page scenario first offset = %d, want 0", offset)
		}
	case <-time.After(time.Second):
		t.Fatal("failed-page scenario did not load its first page")
	}
	app.Scroll("id:search-results", 1600)
	app.WaitFor("id:search-error", time.Second)
	app.WaitFor("id:result-19 >> text:pagination-error-19.txt", time.Second)
	app.Scroll("id:search-results", -1600)
	app.WaitFor("id:result-0 >> text:pagination-error-0.txt", time.Second)
	if app.Find("id:search-results").Content.Height < 20*48 || app.Exists("id:result-20") {
		t.Fatal("a failed next-page request did not preserve the existing results")
	}
	select {
	case offset := <-searchOffsets:
		if offset != 20 {
			t.Fatalf("failed next page offset = %d, want 20", offset)
		}
	case <-time.After(time.Second):
		t.Fatal("failed next page was not requested")
	}
	for len(searchOffsets) > 0 {
		if offset := <-searchOffsets; offset != 20 {
			t.Fatalf("failed page retry offset = %d, want 20", offset)
		}
	}
	if err := bridge.Send("titleSearch.query", map[string]any{"query": "pagination-long"}); err != nil {
		t.Fatal(err)
	}
	app.WaitFor("id:result-0 >> text:pagination-long-0.txt", time.Second)
	maxRows, maxNodes := 0, 0
	checkCells := func() {
		t.Helper()
		rows, nodes := 0, 0
		var count func(*nsgotest.View)
		count = func(view *nsgotest.View) {
			nodes++
			if strings.HasPrefix(view.Props.TestID, "result-") {
				rows++
			}
			for _, child := range view.Children {
				count(child)
			}
		}
		count(app.Find("id:search-results"))
		maxRows, maxNodes = max(maxRows, rows), max(maxNodes, nodes)
		if rows > 40 || nodes > 600 {
			t.Fatalf("virtual list grew past its viewport: %d rows, %d nodes", rows, nodes)
		}
	}
	for offset := 0; offset < longTotal; offset += 20 {
		select {
		case actual := <-searchOffsets:
			if actual != offset {
				t.Fatalf("long list page offset = %d, want %d", actual, offset)
			}
		case <-time.After(time.Second):
			t.Fatalf("long list page %d was not requested", offset)
		}
		app.WaitUntil(time.Second, func() bool {
			return app.Find("id:search-results").Content.Height >= core.Points((offset+20)*48)
		})
		checkCells()
		if offset+20 < longTotal {
			scrollResultsTo(core.Points((offset+20)*48) - app.Find("id:search-results").Frame.Size.Height + 24)
		}
	}
	passes := 3
	if nsgotest.Target() != "" {
		passes = 1
	}
	for pass := range passes {
		for _, index := range []int{longTotal - 1, longTotal / 2, 0, longTotal * 3 / 4, 50} {
			scrollResultsTo(core.Points(index * 48))
			app.WaitFor(fmt.Sprintf("id:result-%d >> text:pagination-long-%d.txt", index, index), time.Second)
			checkCells()
		}
		t.Logf("virtual list pass %d: %d loaded results, peak %d mounted rows / %d nodes", pass+1, longTotal, maxRows, maxNodes)
	}
	if len(app.QueryMounted("id:result-0")) != 0 {
		t.Fatal("offscreen first row remained bound after scrolling away")
	}
	select {
	case offset := <-searchOffsets:
		t.Fatalf("revisiting loaded virtual rows requested offset %d", offset)
	default:
	}
	app.Press("id:result-50")
	app.Key("shift+down")
	if got := app.Find("id:result-51").Parent.Props.DragFileList(); !slices.Equal(got, []string{`C:\fixtures\pagination-long-50.txt`, `C:\fixtures\pagination-long-51.txt`}) {
		t.Fatalf("virtual row range drag = %v", got)
	}
	for range 30 {
		app.Key("down")
	}
	app.WaitFor("id:result-81 >> text:pagination-long-81.txt", time.Second)
	if got := app.Find("id:result-81").Parent.Props.DragFileList(); !slices.Equal(got, []string{`C:\fixtures\pagination-long-81.txt`}) {
		t.Fatalf("keyboard selection after recycling = %v", got)
	}
	multiIndex := longTotal / 2
	scrollResultsTo(core.Points(multiIndex * 48))
	app.PressWith(fmt.Sprintf("id:result-%d", multiIndex), core.Modifiers{Control: true})
	if got := app.Find(fmt.Sprintf("id:result-%d", multiIndex)).Parent.Props.DragFileList(); !slices.Equal(got, []string{`C:\fixtures\pagination-long-81.txt`, fmt.Sprintf(`C:\fixtures\pagination-long-%d.txt`, multiIndex)}) {
		t.Fatalf("cross-viewport multiple selection = %v", got)
	}
	if err := bridge.Send("titleSearch.query", map[string]any{"query": ""}); err != nil {
		t.Fatal(err)
	}
	app.WaitUntil(time.Second, func() bool { return app.Find("id:result-total").Text == "共 2 条结果" })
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

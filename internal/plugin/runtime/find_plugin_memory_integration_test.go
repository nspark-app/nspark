//go:build integration

package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"runtime/debug"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
	"weak"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/bundler"
)

// TestFindPluginMemoryLifecycle 在独立测试进程中区分视图销毁、GC 和物理页归还，
// 不对正在运行的 NSpark 强制 GC，也不将工作集波动作为稳定的单测阈值。
func TestFindPluginMemoryLifecycle(t *testing.T) {
	project, output := os.Getenv("NSPARK_FIND_PROJECT"), os.Getenv("NSPARK_FIND_MEMORY_OUTPUT")
	if project == "" || output == "" {
		t.Skip("set NSPARK_FIND_PROJECT and NSPARK_FIND_MEMORY_OUTPUT for the memory diagnostic")
	}
	if err := os.MkdirAll(output, 0o755); err != nil {
		t.Fatal(err)
	}
	source, err := bundler.Compile(os.DirFS(project), "src/main.tsx")
	if err != nil {
		t.Fatal(err)
	}
	bridge := core.NewHost()
	bridge.Handle("plugin.entry", func(call *core.HostCall) { call.Resolve(map[string]any{"code": "find"}) })
	bridge.Handle("titleSearch.configure", func(call *core.HostCall) { call.Resolve(nil) })
	bridge.Handle("titleSearch.setText", func(call *core.HostCall) { call.Resolve(nil) })
	bridge.Handle("plugin.storage.getItem", func(call *core.HostCall) { call.Resolve(map[string]any{"found": false}) })
	total := 2000
	if nsgotest.Target() != "" {
		total = 200
	}
	bridge.Handle("process.query", func(call *core.HostCall) {
		encoded, _ := json.Marshal(call.Data)
		var request struct{ Args []string }
		if err := json.Unmarshal(encoded, &request); err != nil || len(request.Args) != 1 {
			t.Fatalf("process request = %s: %v", encoded, err)
		}
		var input struct {
			Operation string
			Offset    int
			Limit     int
		}
		if err := json.Unmarshal([]byte(request.Args[0]), &input); err != nil {
			t.Fatal(err)
		}
		var result any
		switch input.Operation {
		case "status":
			result = map[string]any{"running": true, "ready": true, "supported": true}
		case "search":
			files := make([]map[string]any, 0, input.Limit)
			for index := input.Offset; index < min(input.Offset+input.Limit, total); index++ {
				files = append(files, map[string]any{
					"filename": fmt.Sprintf("memory-%d.txt", index), "path": `C:\fixtures`, "ext": "txt",
					"size": 20, "dateModified": "2026-12-14 00:00:00",
				})
			}
			result = map[string]any{"total": total, "list": files}
		case "preview":
			result = map[string]any{"kind": "text", "content": "内存测试预览", "size": 20}
		}
		stdout, _ := json.Marshal(result)
		call.Resolve(map[string]any{"version": 1, "stdout": string(stdout), "exitCode": 0})
	})
	var owner weak.Pointer[core.Scope]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		opened := core.NewSignal(cx, false)
		return core.View{Style: core.Style{FlexGrow: 1}, Children: []core.Node{
			core.View{TestID: "toggle-find", Style: core.Style{Height: core.Pt(32)}, OnPress: func(core.PressEvent) { opened.Set(!opened.Get()) }, Children: []core.Node{core.Text{Content: "切换插件"}}},
			core.Show{When: opened.Get, Then: func(inner *core.Scope) core.Node {
				owner = weak.Make(inner)
				limits := tsx.DefaultLimits
				return tsx.Sandboxed("find-memory", source, tsx.Sandbox{
					Host: bridge, Limits: &limits, Modules: []string{"nspark/native"},
					OnViewRuntime: func(*tsx.ViewRuntime) {},
				})(inner)
			}},
		}}
	}, nsgotest.Size(800, 600), nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}))
	snapshot := func(stage string, profile bool) {
		t.Helper()
		var stats goruntime.MemStats
		goruntime.ReadMemStats(&stats)
		workingSet, _ := nsgotest.ProcessMemory()
		const megabyte = 1024 * 1024
		line := fmt.Sprintf("%s: working_set=%.1f MiB heap_alloc=%.1f MiB heap_inuse=%.1f MiB heap_idle=%.1f MiB heap_released=%.1f MiB runtime_sys=%.1f MiB gc=%d owner_alive=%v\n",
			stage, float64(workingSet)/megabyte, float64(stats.HeapAlloc)/megabyte, float64(stats.HeapInuse)/megabyte,
			float64(stats.HeapIdle)/megabyte, float64(stats.HeapReleased)/megabyte, float64(stats.Sys)/megabyte, stats.NumGC, owner.Value() != nil)
		t.Log(strings.TrimSpace(line))
		file, err := os.OpenFile(filepath.Join(output, "memory.txt"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.WriteString(line); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		if profile {
			file, err := os.Create(filepath.Join(output, stage+".heap"))
			if err != nil {
				t.Fatal(err)
			}
			if err := pprof.WriteHeapProfile(file); err != nil {
				t.Fatal(err)
			}
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
	goruntime.GC()
	debug.FreeOSMemory()
	snapshot("baseline", true)
	for cycle := 1; cycle <= 3; cycle++ {
		app.Press("id:toggle-find")
		app.WaitFor("id:result-0", 5*time.Second)
		for count := 20; count < total; count += 20 {
			app.WaitUntil(time.Second, func() bool { return app.Find("id:search-results").Content.Height >= core.Points(count*48) })
			if nsgotest.Target() == "" {
				app.ScrollTo("id:search-results", core.Point{Y: core.Points(count*48) - app.Find("id:search-results").Frame.Size.Height + 24})
				app.Settle()
			} else {
				app.Scroll("id:search-results", 1000)
			}
		}
		app.WaitUntil(time.Second, func() bool { return app.Find("id:search-results").Content.Height >= core.Points(total*48) })
		snapshot(fmt.Sprintf("cycle-%d-loaded", cycle), false)
		app.Press("id:toggle-find")
		app.WaitForGone("id:find-app", time.Second)
		if len(app.QueryMounted("id:search-results")) != 0 {
			t.Fatal("result list is still mounted after disposal")
		}
		snapshot(fmt.Sprintf("cycle-%d-disposed", cycle), false)
		goruntime.GC()
		snapshot(fmt.Sprintf("cycle-%d-gc", cycle), false)
		goruntime.GC()
		snapshot(fmt.Sprintf("cycle-%d-gc-settled", cycle), true)
		debug.FreeOSMemory()
		snapshot(fmt.Sprintf("cycle-%d-released", cycle), false)
		if owner.Value() != nil {
			t.Fatal("disposed plugin owner is still retained after collection")
		}
	}
}

//go:build integration

package runtime

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/project"
)

// 使用开发工具实际生成的源码，验证存储示例在两次打开之间保留数据。
func TestGeneratedStorageExample(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "counter")
	plugin, err := project.Create(t.Context(), directory, project.CreateOptions{
		ID: sessionTestID, Name: "计数器", Version: "1.0.0", Example: "storage",
		HostAPIVersion: project.SupportedHostAPIVersion, NSGoVersion: project.SupportedNSGoVersion,
	})
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(filepath.Join(directory, project.DefaultSource))
	if err != nil {
		t.Fatal(err)
	}
	store, record, _ := sessionFixture(t, compileSessionSource(t, string(source)), func(record *catalog.Record) {
		record.Manifest = plugin
	})
	first := newFixtureSession(t, t.Context(), store, record)
	second := newFixtureSession(t, t.Context(), store, record)
	var active *core.Signal[*Session]
	app := nsgotest.Start(t, func(owner *core.Scope) core.Node {
		active = core.NewSignal(owner, first)
		return core.Dynamic(func(scope *core.Scope) core.Node {
			node, err := active.Get().Mount(scope)
			if err != nil {
				panic(err)
			}
			return node
		})
	})
	for index, message := range []string{"已保存计数 1", "已保存计数 2"} {
		app.WaitFor("id:example-action", 3*time.Second)
		app.Press("id:example-action")
		app.WaitUntil(3*time.Second, func() bool { return app.Find("id:example-status").Text == message })
		if index == 0 {
			app.Post(func() {
				first.Close()
				active.Set(second)
			})
		}
	}
}

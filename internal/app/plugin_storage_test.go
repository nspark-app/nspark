package app

import (
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

// readPartition 在应用图线程读取指定插件分区的一个键。
func readPartition(t *testing.T, app *nsgotest.App, cx *core.Scope, id, key string) string {
	t.Helper()
	var value string
	app.Post(func() {
		part := cx.Child()
		part.Run(func() {
			part.ProvideStorage(id, 0)
			value, _ = part.Storage().GetItem(key)
		})
		part.Dispose()
	})
	app.Settle()

	return value
}

// TestClearPluginStorageOnlyClearsTargetPartition 验证按插件 ID 清除存储分区
// 不会影响其他插件的数据。
func TestClearPluginStorageOnlyClearsTargetPartition(t *testing.T) {
	var cx *core.Scope
	app := nsgotest.StartApp(t, func(scope *core.Scope) { cx = scope }, testDesktopEnvironment())

	app.Post(func() {
		for _, fixture := range []struct{ id, key, value string }{
			{id: "dev.example.one", key: "k", value: "1"},
			{id: "dev.example.two", key: "k", value: "2"},
		} {
			part := cx.Child()
			part.Run(func() {
				part.ProvideStorage(fixture.id, 0)
				if err := part.Storage().SetItem(fixture.key, fixture.value); err != nil {
					t.Errorf("SetItem(%q) error = %v", fixture.id, err)
				}
			})
			part.Dispose()
		}
	})
	app.Settle()

	var clearErr error
	app.Post(func() { clearErr = clearPluginStorage(cx, "dev.example.one") })
	app.Settle()
	if clearErr != nil {
		t.Fatalf("clearPluginStorage() error = %v", clearErr)
	}
	if got := readPartition(t, app, cx, "dev.example.one", "k"); got != "" {
		t.Fatalf("目标分区未清空：%q", got)
	}
	if got := readPartition(t, app, cx, "dev.example.two", "k"); got != "2" {
		t.Fatalf("其他插件分区被误删：%q", got)
	}
}

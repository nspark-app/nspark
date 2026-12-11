package settings

import (
	"slices"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
)

func startGrantsApp(t *testing.T, seed map[string]string) (*nsgotest.App, *core.Scope) {
	t.Helper()
	var scope *core.Scope
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		scope = cx
		return core.View{}
	}, nsgotest.Storage(seed))

	return app, scope
}

// TestPluginGrantsDefaultsAndPersistence 验证缺失键沿用声明、保存后只按名单放行。
func TestPluginGrantsDefaultsAndPersistence(t *testing.T) {
	declared := []string{"plugin.storage", "clipboard.read"}
	app, scope := startGrantsApp(t, nil)

	var defaultGrants []string
	app.Post(func() { defaultGrants = ReadPluginGrants(scope, "dev.example.demo", declared) })
	app.Settle()
	if !slices.Equal(defaultGrants, declared) {
		t.Fatalf("默认授予 = %v，期望声明集合 %v", defaultGrants, declared)
	}

	var saveErr error
	app.Post(func() { saveErr = SavePluginGrants(scope, "dev.example.demo", declared, []string{"plugin.storage"}) })
	app.Settle()
	if saveErr != nil {
		t.Fatalf("SavePluginGrants() error = %v", saveErr)
	}
	var granted []string
	app.Post(func() { granted = ReadPluginGrants(scope, "dev.example.demo", declared) })
	app.Settle()
	if !slices.Equal(granted, []string{"plugin.storage"}) {
		t.Fatalf("撤销后授予 = %v", granted)
	}
}

// TestPluginGrantsFailClosedAndRejectEscalation 验证损坏数据回到空集、未声明能力不能授予。
func TestPluginGrantsFailClosedAndRejectEscalation(t *testing.T) {
	declared := []string{"plugin.storage"}
	app, scope := startGrantsApp(t, map[string]string{
		pluginGrantsKey("dev.example.demo"): "{not json",
	})

	var granted []string
	app.Post(func() { granted = ReadPluginGrants(scope, "dev.example.demo", declared) })
	app.Settle()
	if len(granted) != 0 {
		t.Fatalf("损坏授予数据 = %v，期望空集", granted)
	}

	var saveErr error
	app.Post(func() { saveErr = SavePluginGrants(scope, "dev.example.demo", declared, []string{"network"}) })
	app.Settle()
	if saveErr == nil {
		t.Fatal("未声明能力不应保存成功")
	}
}

// TestResetPluginGrantsRestoresInstallDefault 验证卸载后删除名单，重新安装回到声明默认。
func TestResetPluginGrantsRestoresInstallDefault(t *testing.T) {
	declared := []string{"plugin.storage"}
	app, scope := startGrantsApp(t, nil)
	var saveErr, resetErr error
	app.Post(func() {
		saveErr = SavePluginGrants(scope, "dev.example.demo", declared, nil)
		resetErr = ResetPluginGrants(scope, "dev.example.demo")
	})
	app.Settle()
	if saveErr != nil || resetErr != nil {
		t.Fatalf("保存/重置错误 = %v, %v", saveErr, resetErr)
	}
	var granted []string
	app.Post(func() { granted = ReadPluginGrants(scope, "dev.example.demo", declared) })
	app.Settle()
	if !slices.Equal(granted, declared) {
		t.Fatalf("重置后授予 = %v，期望声明默认 %v", granted, declared)
	}
}

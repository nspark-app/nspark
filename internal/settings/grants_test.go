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

func TestSensitivePluginPermissions(test *testing.T) {
	const id = "dev.example.demo"
	declared := []string{"plugin.storage", "network", "filesystem.read", "filesystem.write", "process.launch", "process.query"}
	app, scope := startGrantsApp(test, nil)
	check := func(granted, pending []string) {
		test.Helper()
		var permissions PluginPermissions
		app.Post(func() { permissions = ReadPluginPermissions(scope, id, declared) })
		app.Settle()
		if permissions.Granted == nil || !slices.Equal(permissions.Granted, granted) || !slices.Equal(permissions.Pending, pending) {
			test.Fatalf("实际权限 = %+v，期望已授权 %v，待确认 %v", permissions, granted, pending)
		}
	}
	set := func(name string, enabled bool) {
		test.Helper()
		var err error
		app.Post(func() { err = SetPluginGrant(scope, id, declared, name, enabled) })
		app.Settle()
		if err != nil {
			test.Fatal(err)
		}
	}
	version := func() uint64 {
		test.Helper()
		var permissions PluginPermissions
		app.Post(func() { permissions = ReadPluginPermissions(scope, id, declared) })
		app.Settle()
		return permissions.PolicyVersion
	}
	check(declared[:2], declared[2:])
	if got := version(); got != 0 {
		test.Fatalf("初始授权策略版本 = %d，期望 0", got)
	}
	set("filesystem.read", true)
	check(declared[:3], declared[3:])
	if got := version(); got != 1 {
		test.Fatalf("首次授权后策略版本 = %d，期望 1", got)
	}
	set("filesystem.write", false)
	check(declared[:3], declared[4:])
	set("filesystem.read", false)
	check(declared[:2], declared[4:])
	set("filesystem.write", true)
	check([]string{"plugin.storage", "network", "filesystem.write"}, declared[4:])
}

func TestPluginPermissionsLegacyAndCorruptRecords(test *testing.T) {
	const id = "dev.example.demo"
	declared := []string{"plugin.storage", "filesystem.read", "filesystem.write"}
	app, scope := startGrantsApp(test, map[string]string{pluginGrantsKey(id): `["plugin.storage","filesystem.read"]`})
	var permissions PluginPermissions
	app.Post(func() { permissions = ReadPluginPermissions(scope, id, declared) })
	app.Settle()
	if !slices.Equal(permissions.Granted, declared[:1]) || !slices.Equal(permissions.Pending, declared[1:2]) {
		test.Fatalf("旧名单未保留撤销或错误授予敏感能力：%+v", permissions)
	}
	for _, value := range []string{"null", "{", `{"filesystem.read":"yes"}`, `[]`} {
		app.Post(func() {
			_ = scope.Storage().SetItem(pluginGrantsKey(id), value)
			permissions = ReadPluginPermissions(scope, id, declared)
		})
		app.Settle()
		if permissions.Granted == nil || len(permissions.Granted) != 0 || len(permissions.Pending) != 0 {
			test.Fatalf("%s 不应允许调用或发起新请求：%+v", value, permissions)
		}
	}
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

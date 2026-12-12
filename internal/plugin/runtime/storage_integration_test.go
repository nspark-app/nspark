//go:build integration

package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

const storageHostClientSource = `const storage = {
  getItem: async key => {
    const result = await host.call("plugin.storage.getItem", {version: 1, key});
    return result.found ? result.value : null;
  },
  setItem: (key, value) => host.call("plugin.storage.setItem", {version: 1, key, value}),
  removeItem: key => host.call("plugin.storage.removeItem", {version: 1, key}),
  keys: () => host.call("plugin.storage.keys", {version: 1}),
  clear: () => host.call("plugin.storage.clear", {version: 1}),
};`

// storagePluginSource 首次运行写入，随后运行读取同一键，用于验证多实例共享
// 持久化数据以及授权后的 Host storage 方法。
const storagePluginSource = `import { mount, signal, Text, host } from "nsgo";
` + storageHostClientSource + `
const out = signal("waiting");
mount(() => <Text testID="storage-result">{out}</Text>);
(async () => {
  try {
    const before = await storage.getItem("alpha");
    if (!before) {
      await storage.setItem("alpha", "written");
      out.set("written");
    } else {
      out.set("read:" + before);
    }
  } catch (e) {
    out.set("error:" + e.message);
  }
})();`

const largeStoragePluginSource = `import { mount, signal, Text, host } from "nsgo";
` + storageHostClientSource + `
const out = signal("waiting");
mount(() => <Text testID="storage-result">{out}</Text>);
(async () => {
  try {
    const value = "x".repeat(6 * 1024 * 1024);
    await storage.setItem("large", value);
    const stored = await storage.getItem("large");
    const keys = await storage.keys();
    if (!keys.keys.includes("large") || stored.length !== value.length) {
      out.set("mismatch");
      return;
    }
    await storage.removeItem("large");
    const removed = await storage.getItem("large");
    await storage.setItem("clear", "me");
    await storage.clear();
    const afterClear = await storage.keys();
    out.set(removed === null && afterClear.keys.length === 0 ? "written" : "mismatch");
  } catch (e) {
    out.set("error:" + e.message);
  }
})();`

// TestPluginStorageSharedAcrossInstances 验证声明 plugin.storage 后两个先后
// 运行的会话共享同一插件空间：第一个写入，第二个读到相同值。
func TestPluginStorageSharedAcrossInstances(t *testing.T) {
	code := compileSessionSource(t, storagePluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	first := newFixtureSession(t, t.Context(), store, record)
	second := newFixtureSession(t, t.Context(), store, record)

	var phase *core.Signal[int]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		phase = core.NewSignal(cx, 0)
		mounted := func(s *Session) func(*core.Scope) core.Node {
			return func(cx *core.Scope) core.Node {
				node, err := s.Mount(cx)
				if err != nil {
					panic(err)
				}
				return node
			}
		}
		return core.Group{
			core.Show{When: func() bool { return phase.Get() == 0 }, Then: mounted(first)},
			core.Show{When: func() bool { return phase.Get() == 1 }, Then: mounted(second)},
		}
	})
	t.Cleanup(func() {
		first.Close()
		second.Close()
	})

	app.WaitUntil(5*time.Second, func() bool { return app.Find("id:storage-result").Text == "written" })
	app.Post(func() {
		first.Close()
		phase.Set(1)
	})
	app.WaitUntil(5*time.Second, func() bool { return app.Find("id:storage-result").Text == "read:written" })
}

// TestPluginStorageAcceptsValueAboveFormerPartitionLimit 验证单插件数据超过
// 原 1 MiB 分区和 NSGo 5 MiB 应用 Store 限额以上仍可写入，并验证键枚举、删除与清空。
func TestPluginStorageAcceptsValueAboveFormerPartitionLimit(t *testing.T) {
	code := compileSessionSource(t, largeStoragePluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	session := newFixtureSession(t, t.Context(), store, record)
	t.Cleanup(session.Close)

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(10*time.Second, func() bool {
		return app.Find("id:storage-result").Text == "written"
	})
}

func TestPluginStorageMigratesLegacyNSGoPartition(t *testing.T) {
	code := compileSessionSource(t, storagePluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	session := newFixtureSession(t, t.Context(), store, record)
	t.Cleanup(session.Close)
	pluginData, err := store.PluginStorage(record.Manifest.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := pluginData.SetItem(t.Context(), "alpha", "current-value"); err != nil {
		t.Fatal(err)
	}
	var scope *core.Scope
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		scope = cx
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	}, nsgotest.Storage(map[string]string{
		"\x00" + record.Manifest.ID + "\x00alpha": "legacy-value",
		"\x00" + record.Manifest.ID + "\x00beta":  "migrated-value",
	}))
	app.WaitUntil(5*time.Second, func() bool {
		return app.Find("id:storage-result").Text == "read:current-value"
	})

	if got, found, err := pluginData.GetItem(t.Context(), "alpha"); err != nil || !found || got != "current-value" {
		t.Fatalf("migrated GetItem() = (%q, %v, %v)", got, found, err)
	}
	if got, found, err := pluginData.GetItem(t.Context(), "beta"); err != nil || !found || got != "migrated-value" {
		t.Fatalf("legacy-only GetItem() = (%q, %v, %v)", got, found, err)
	}
	var legacyKeys []string
	app.Post(func() {
		legacyScope := scope.Child()
		legacyScope.Run(func() {
			legacyScope.ProvideStorage(record.Manifest.ID, 0)
			legacyKeys = legacyScope.Storage().Keys()
		})
		legacyScope.Dispose()
	})
	app.Settle()
	if len(legacyKeys) != 0 {
		t.Fatalf("legacy NSGo partition still contains keys: %q", legacyKeys)
	}
}

func TestPluginStorageMigrationFailurePreservesLegacyPartition(t *testing.T) {
	code := compileSessionSource(t, storagePluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	session := newFixtureSession(t, t.Context(), store, record)
	t.Cleanup(session.Close)
	var scope *core.Scope
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		scope = cx
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	}, nsgotest.Storage(map[string]string{
		"\x00" + record.Manifest.ID + "\x00good":  "migrated-value",
		"\x00" + record.Manifest.ID + "\x00z\xff": "invalid-key",
	}))
	app.WaitUntil(5*time.Second, func() bool {
		return session.State().Phase == PhaseClosed
	})

	var legacyKeys []string
	app.Post(func() {
		legacyScope := scope.Child()
		legacyScope.Run(func() {
			legacyScope.ProvideStorage(record.Manifest.ID, 0)
			legacyKeys = legacyScope.Storage().Keys()
		})
		legacyScope.Dispose()
	})
	app.Settle()
	if len(legacyKeys) != 2 {
		t.Fatalf("legacy partition keys after failed migration = %q, want both original keys", legacyKeys)
	}
}

// TestPluginStorageRevokedDeniesStorage 验证声明 plugin.storage 但未授予时，
// 运行时的 Storage 调用仍被拒绝。
func TestPluginStorageRevokedDeniesStorage(t *testing.T) {
	code := compileSessionSource(t, storagePluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	options := sessionOptions()
	options.GrantedCapabilities = []string{}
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
	})
	app.WaitUntil(5*time.Second, func() bool {
		text := app.Find("id:storage-result").Text
		return strings.HasPrefix(text, "error:")
	})
	if !strings.HasPrefix(app.Find("id:storage-result").Text, "error:") {
		t.Fatalf("未授权 Storage Host 调用未被拒绝：%q", app.Find("id:storage-result").Text)
	}
	if session.State().Phase != PhaseRunning {
		t.Fatalf("拒绝存储请求结束了会话：%+v", session.State())
	}
}

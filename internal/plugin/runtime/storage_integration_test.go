//go:build integration

package runtime

import (
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

// storagePluginSource 首次运行写入分区，随后运行读取同一键，用于验证
// 多实例共享持久化数据和声明能力后 Storage 可用。
const storagePluginSource = `import { mount, signal, Text, Storage } from "nsgo";
const out = signal("waiting");
mount(() => <Text testID="storage-result">{out}</Text>);
(async () => {
  try {
    const before = await Storage.getItem("alpha");
    if (!before) {
      await Storage.setItem("alpha", "written");
      out.set("written");
    } else {
      out.set("read:" + before);
    }
  } catch (e) {
    out.set("error:" + e.message);
  }
})();`

// TestPluginStorageSharedAcrossInstances 验证声明 plugin.storage 后两个先后
// 运行的会话共享同一插件分区：第一个写入，第二个读到相同值。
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

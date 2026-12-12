//go:build integration

package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

const temporaryDirectoryPluginSource = `import { mount, signal, Text, host } from "nsgo";
const result = signal("waiting");
mount(() => <Text testID="temporary-result">{result}</Text>);
host.call("plugin.storage.getTempDirectory", {version: 1}).then(
  reply => result.set(reply.version === 1 ? reply.path : "wrong version"),
  error => result.set("denied:" + error.code)
);`

// TestPluginTemporaryDirectorySharedAcrossInstances 执行自制 TSX，核对真实 Host 交付路径。
func TestPluginTemporaryDirectorySharedAcrossInstances(test *testing.T) {
	code := compileSessionSource(test, temporaryDirectoryPluginSource)
	store, record, root := sessionFixture(test, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	first := newFixtureSession(test, test.Context(), store, record)
	second := newFixtureSession(test, test.Context(), store, record)
	app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
		mount := func(session *Session) func(*core.Scope) core.Node {
			return func(view *core.Scope) core.Node {
				node, err := session.Mount(view)
				if err != nil {
					panic(err)
				}
				return node
			}
		}
		return core.View{Children: []core.Node{
			core.View{TestID: "first", Children: []core.Node{core.Dynamic(mount(first))}},
			core.View{TestID: "second", Children: []core.Node{core.Dynamic(mount(second))}},
		}}
	})
	expected := filepath.Join(root, "plugin-temp", record.Manifest.ID)
	for _, selector := range []string{"id:first >> id:temporary-result", "id:second >> id:temporary-result"} {
		app.WaitUntil(5*time.Second, func() bool { return app.Find(selector).Text == expected })
	}
	if info, err := os.Stat(expected); err != nil || !info.IsDir() {
		test.Fatal("Host 交付了不存在的临时目录")
	}
	app.Post(first.Close)
	app.WaitUntil(time.Second, func() bool { return first.State().Phase == PhaseClosed })
	if _, err := os.Stat(expected); err != nil {
		test.Fatal("关闭一个实例提前删除了共享临时目录")
	}
	app.Post(second.Close)
	app.WaitUntil(time.Second, func() bool { return second.State().Phase == PhaseClosed })
}

func TestPluginTemporaryDirectoryDeniedWithoutGrant(test *testing.T) {
	code := compileSessionSource(test, temporaryDirectoryPluginSource)
	store, record, root := sessionFixture(test, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	options := sessionOptions()
	options.GrantedCapabilities = []string{}
	session, err := New(test.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(session.Close)
	app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
		node, err := session.Mount(scope)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(5*time.Second, func() bool {
		return strings.HasPrefix(app.Find("id:temporary-result").Text, "denied:")
	})
	if _, err := os.Lstat(filepath.Join(root, "plugin-temp")); !os.IsNotExist(err) {
		test.Fatal("未授权请求创建了临时目录")
	}
}

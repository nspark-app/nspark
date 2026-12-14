//go:build integration

package runtime

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

func resourcePluginSource() string {
	return `import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="resource-result">{output()}</Text>);
(async () => {
  const result = {};
  for (const [name, request] of [
    ["read", {version: 1, path: "assets/data.bin"}],
    ["empty", {version: 1, path: "assets/empty.bin"}],
    ["limited", {version: 1, path: "assets/data.bin", maxBytes: 3}],
    ["identity", {version: 1, path: "assets/data.bin", transactionId: "other"}],
    ["missing", {version: 1, path: "assets/missing.bin"}],
    ["traversal", {version: 1, path: "assets/../manifest.json"}],
  ]) {
    try { result[name] = await host.call("plugin.resource.read", request); }
    catch (error) { result[name] = {code: error.code, message: error.message}; }
  }
  output.set(JSON.stringify(result));
})();`
}

func writeResourceFixture(t *testing.T, root string, record catalog.Record, data []byte) {
	t.Helper()
	resourceDirectory := filepath.Join(root, filepath.FromSlash(record.Directory), "assets")
	if err := os.MkdirAll(resourceDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resourceDirectory, "data.bin"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resourceDirectory, "empty.bin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestResourceHostReadsInstalledPackageResource(t *testing.T) {
	code := compileSessionSource(t, resourcePluginSource())
	store, record, root := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Resource}
	})
	data := []byte{0, 0xff, 1, 2}
	writeResourceFixture(t, root, record, data)
	session := newFixtureSession(t, t.Context(), store, record)

	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		node, err := session.Mount(scope)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(5*time.Second, func() bool {
		return app.Find("id:resource-result").Text != "waiting"
	})

	var result map[string]map[string]any
	if err := json.Unmarshal([]byte(app.Find("id:resource-result").Text), &result); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]byte{"read": data, "empty": nil} {
		got := result[name]
		if got["version"] != float64(ResourceVersion) || got["data"] != base64.StdEncoding.EncodeToString(want) || got["bytes"] != float64(len(want)) {
			t.Errorf("resource %s = %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]string{
		"missing": core.CodeNotFound, "traversal": ResourceInvalidRequestCode,
		"limited": ResourceTooLargeCode, "identity": ResourceInvalidRequestCode,
	} {
		if got := result[name]["code"]; got != want {
			t.Errorf("resource %s code = %v, want %s", name, got, want)
		}
	}
}

func TestResourceHostRequiresCapabilityGrant(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="resource-denied">{output()}</Text>);
host.call("plugin.resource.read", {version: 1, path: "assets/data.bin"})
  .then(() => output.set("unexpected"), error => output.set(error.code));`)
	store, record, root := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Resource}
	})
	writeResourceFixture(t, root, record, []byte("private"))
	for _, testCase := range []struct {
		name      string
		bindTitle bool
		want      string
	}{
		{name: "no host", want: core.CodeUnavailable},
		{name: "title host", bindTitle: true, want: core.CodeAccessDenied},
	} {
		t.Run(testCase.name, func(test *testing.T) {
			options := sessionOptions()
			options.GrantedCapabilities = []string{}
			session, err := New(test.Context(), store, record.Manifest.ID, record.TransactionID, options)
			if err != nil {
				test.Fatal(err)
			}
			test.Cleanup(session.Close)
			if session.resources != nil || slices.Contains(session.sandbox().Capabilities.Host, ResourceReadMethod) {
				test.Fatal("ungranted resource capability was exposed")
			}
			app := nsgotest.Start(test, func(scope *core.Scope) core.Node {
				if testCase.bindTitle {
					if err := session.BindTitleSearch(titlesearch.New(scope)); err != nil {
						panic(err)
					}
				}
				node, mountErr := session.Mount(scope)
				if mountErr != nil {
					panic(mountErr)
				}
				return node
			})
			app.WaitUntil(5*time.Second, func() bool {
				return app.Find("id:resource-denied").Text != "waiting"
			})
			if got := app.Find("id:resource-denied").Text; got != testCase.want {
				test.Fatalf("resource denial = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestResourceHostLimitsConcurrentReadsAndCancelsOnClose(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="resource-busy">{output()}</Text>);
for (let index = 0; index < 5; index++) {
  host.call("plugin.resource.read", {version: 1, path: "assets/data.bin"})
    .then(() => output.set("unexpected"), error => output.set(error.code));
}`)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Resource}
	})
	started := make(chan context.Context, 5)
	options := sessionOptions()
	options.Resources = resourceReaderFunc(func(ctx context.Context, _, _, _ string, _ install.ResourcePolicy) (install.Resource, error) {
		started <- ctx
		<-ctx.Done()
		return install.Resource{}, ctx.Err()
	})
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		node, mountErr := session.Mount(scope)
		if mountErr != nil {
			panic(mountErr)
		}
		return node
	})
	app.WaitFor("text:"+ResourceBusyCode, 5*time.Second)
	app.WaitUntil(5*time.Second, func() bool { return len(started) == resourceMaxConcurrent })
	session.Close()
	for range resourceMaxConcurrent {
		if err := (<-started).Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("resource read after session close = %v, want canceled", err)
		}
	}
}

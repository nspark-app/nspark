//go:build integration

package runtime

import (
	"encoding/base64"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

func resourcePluginSource() string {
	return `import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="resource-result">{output()}</Text>);
(async () => {
  const result = {};
  for (const [name, request] of [
    ["read", {version: 1, path: "assets/data.bin"}],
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

	var result map[string]any
	if err := json.Unmarshal([]byte(app.Find("id:resource-result").Text), &result); err != nil {
		t.Fatal(err)
	}
	readResult, ok := result["read"].(map[string]any)
	if !ok || readResult["data"] != base64.StdEncoding.EncodeToString(data) || readResult["bytes"] != float64(len(data)) {
		t.Fatalf("resource read result = %v", result["read"])
	}
	missingResult, ok := result["missing"].(map[string]any)
	if !ok || missingResult["code"] != "ENOENT" {
		t.Fatalf("missing resource result = %v", result["missing"])
	}
	traversalResult, ok := result["traversal"].(map[string]any)
	if !ok || traversalResult["code"] != ResourceInvalidRequestCode {
		t.Fatalf("traversal resource result = %v", result["traversal"])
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
	options := sessionOptions()
	options.GrantedCapabilities = []string{}
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	if session.resources != nil || slices.Contains(session.sandbox().Capabilities.Host, ResourceReadMethod) {
		t.Fatal("ungranted resource capability was exposed")
	}

	app := nsgotest.Start(t, func(scope *core.Scope) core.Node {
		node, mountErr := session.Mount(scope)
		if mountErr != nil {
			panic(mountErr)
		}
		return node
	})
	app.WaitUntil(5*time.Second, func() bool {
		return app.Find("id:resource-denied").Text != "waiting"
	})
	if got := app.Find("id:resource-denied").Text; got == "unexpected" || got == "" {
		t.Fatalf("resource denial unexpectedly succeeded: %q", got)
	}
}

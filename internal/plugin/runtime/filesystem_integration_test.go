//go:build integration

package runtime

import (
	"encoding/base64"
	"fmt"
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

func filesystemPluginSource(path string) string {
	return fmt.Sprintf(`import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="filesystem-result">{output}</Text>);
(async () => {
  try {
    const written = await host.call("filesystem.write", {
      version: 1, path: %q, data: "AAH//g==", encoding: "base64"
    });
    const read = await host.call("filesystem.read", {version: 1, path: %q});
    output.set(JSON.stringify({written, read}));
  } catch (error) {
    output.set(JSON.stringify({code: error.code, message: error.message}));
  }
})();`, path, path)
}

func TestFilesystemHostReadsAndAtomicallyWritesForGrantedSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugin-output.bin")
	code := compileSessionSource(t, filesystemPluginSource(path))
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.FilesystemRead, capability.FilesystemWrite}
	})
	session := newFixtureSession(t, t.Context(), store, record)

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(5*time.Second, func() bool {
		return app.Find("id:filesystem-result").Text != "waiting"
	})
	if got := app.Find("id:filesystem-result").Text; !strings.Contains(got, `"data":"AAH//g=="`) ||
		!strings.Contains(got, `"bytes":4`) {
		t.Fatalf("filesystem host result = %q", got)
	}
	data, err := os.ReadFile(path)
	want := []byte{0, 1, 0xff, 0xfe}
	if err != nil || base64.StdEncoding.EncodeToString(data) != "AAH//g==" || len(data) != len(want) {
		t.Fatalf("written file = %v, %v", data, err)
	}
}

func TestFilesystemHostRequiresSessionGrant(t *testing.T) {
	path := filepath.Join(t.TempDir(), "must-not-exist.bin")
	code := compileSessionSource(t, filesystemPluginSource(path))
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.FilesystemRead, capability.FilesystemWrite}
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
		return app.Find("id:filesystem-result").Text != "waiting"
	})
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("ungranted session created a file: %v", err)
	}
}

func TestFilesystemHostRejectsConcurrentOverflow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "must-not-exist.bin")
	source := fmt.Sprintf(`import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="filesystem-busy-result">{output}</Text>);
host.call("filesystem.write", {version: 1, path: %q, data: "x"})
  .then(() => output.set("unexpected success"), error => output.set(error.code));`, path)
	code := compileSessionSource(t, source)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.FilesystemWrite}
	})
	session := newFixtureSession(t, t.Context(), store, record)
	for range filesystemMaxConcurrentOperations {
		session.filesystem.slots <- struct{}{}
	}
	defer func() {
		for range filesystemMaxConcurrentOperations {
			<-session.filesystem.slots
		}
	}()

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(5*time.Second, func() bool {
		return app.Find("id:filesystem-busy-result").Text != "waiting"
	})
	if got := app.Find("id:filesystem-busy-result").Text; got != FilesystemBusyCode {
		t.Fatalf("overflow request outcome = %q", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("overflow request created a file: %v", err)
	}
}

func TestFilesystemHostRejectsForgedIdentityFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "must-not-exist.bin")
	source := fmt.Sprintf(`import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="filesystem-forged">{output}</Text>);
host.call("filesystem.write", {
  version: 1, path: %q, data: "x", pluginID: "forged"
}).then(() => output.set("unexpected success"), error => output.set(error.code));`, path)
	code := compileSessionSource(t, source)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.FilesystemWrite}
	})
	session := newFixtureSession(t, t.Context(), store, record)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(5*time.Second, func() bool {
		return app.Find("id:filesystem-forged").Text != "waiting"
	})
	if got := app.Find("id:filesystem-forged").Text; got != FilesystemInvalidRequestCode {
		t.Fatalf("forged request outcome = %q", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("forged request created a file: %v", err)
	}
}

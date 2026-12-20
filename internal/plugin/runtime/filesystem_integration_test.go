//go:build integration

package runtime

import (
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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

func TestFilesystemNativePickAndSaveUseSystemDialogs(t *testing.T) {
	inputPath := filepath.Join(t.TempDir(), "picked.txt")
	const input = "native picker bytes"
	if err := os.WriteFile(inputPath, []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(t.TempDir(), "saved.txt")
	source := `import { mount, signal, Text, host } from "nsgo";
import { Button } from "nsgo/ui";
const result = signal("waiting");
mount(() => <><Text testID="filesystem-result">{result()}</Text><Button testID="filesystem-pick" text="Pick and save" onPress={() => { void run(); }} /></>);
async function run() {
  try {
    const picked = await host.call("filesystem.pick", {version: 1, types: [".txt"], title: "Pick test file", button: "Open"});
    if (picked.canceled || picked.files?.length !== 1) throw new Error("picker canceled");
    const file = picked.files[0];
    const saved = await host.call("filesystem.save", {version: 1, name: "saved.txt", mime: "text/plain", data: file.data});
    result.set(JSON.stringify({name: file.name, data: file.data, saved}));
  } catch (error) { result.set(JSON.stringify({code: error.code, message: error.message})); }
}`
	code := compileSessionSource(t, source)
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
	app.PickFiles = func(request nsgotest.FilePick) []core.File {
		if request.Title != "Pick test file" || request.Button != "Open" || !slices.Equal(request.Types, []string{".txt"}) {
			t.Errorf("file picker request = %+v", request)
		}
		return []core.File{{Name: filepath.Base(inputPath), MIME: "text/plain", Path: inputPath, Size: int64(len(input))}}
	}
	app.SaveFile = func(request nsgotest.FileSave) string {
		if request.Name != "saved.txt" || request.MIME != "text/plain" || string(request.Data) != input {
			t.Errorf("save dialog request = %+v", request)
		}
		if err := os.WriteFile(outputPath, request.Data, 0o600); err != nil {
			t.Errorf("write simulated save destination: %v", err)
			return ""
		}
		return outputPath
	}
	app.Press("id:filesystem-pick")
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		app.Settle()
		if app.Find("id:filesystem-result").Text != "waiting" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if app.Find("id:filesystem-result").Text == "waiting" {
		t.Fatalf("system picker/save host call did not complete: file picker requests=%+v", app.FilePicks)
	}
	got := app.Find("id:filesystem-result").Text
	if !strings.Contains(got, `"name":"picked.txt"`) ||
		!strings.Contains(got, `"data":"`+base64.StdEncoding.EncodeToString([]byte(input))+`"`) ||
		!strings.Contains(got, `"saved":true`) || !strings.Contains(got, `"bytes":19`) {
		t.Fatalf("system picker/save bridge result = %q", got)
	}
	data, err := os.ReadFile(outputPath)
	if err != nil || string(data) != input {
		t.Fatalf("saved bytes = %q, %v", data, err)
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

func TestFilesystemPendingGrantGatesConcurrentOperations(t *testing.T) {
	firstPath := filepath.Join(t.TempDir(), "first.bin")
	secondPath := filepath.Join(t.TempDir(), "second.bin")
	source := fmt.Sprintf(`import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="filesystem-pending-result">{output()}</Text>);
Promise.all([
  host.call("filesystem.write", {version: 1, path: %q, data: "first"}),
  host.call("filesystem.write", {version: 1, path: %q, data: "second"})
]).then(() => output.set("written"), error => output.set(error.code));`, firstPath, secondPath)
	store, record, _ := sessionFixture(t, compileSessionSource(t, source), func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.FilesystemWrite}
	})
	options := sessionOptions()
	options.GrantedCapabilities = []string{}
	options.PendingCapabilities = []string{capability.FilesystemWrite}
	var confirmations, changes atomic.Int32
	options.CapabilitiesChanged = func() { changes.Add(1) }
	options.ConfirmCapability = func(_ context.Context, identity Identity, name string, version uint64) (CapabilityDecision, error) {
		confirmations.Add(1)
		if identity.PluginID != record.Manifest.ID || name != capability.FilesystemWrite || version != 0 {
			t.Errorf("confirmation identity = %+v, capability = %q, policy = %d", identity, name, version)
		}
		return CapabilityGranted, nil
	}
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
		return app.Find("id:filesystem-pending-result").Text != "waiting"
	})
	if got := app.Find("id:filesystem-pending-result").Text; got != "written" {
		t.Fatalf("filesystem operations returned %q", got)
	}
	for path, want := range map[string]string{firstPath: "first", secondPath: "second"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("written file %q = %q, %v", path, data, err)
		}
	}
	if got := confirmations.Load(); got != 1 {
		t.Fatalf("concurrent permission confirmation called %d times, want one", got)
	}
	if got := changes.Load(); got != 1 {
		t.Fatalf("授权变更通知次数 = %d，期望 1", got)
	}
	granted := session.GrantedCapabilities()
	if !slices.Contains(granted, capability.FilesystemWrite) {
		t.Fatalf("confirmed capability is absent from the session snapshot: %v", granted)
	}
	clear(granted)
	if !slices.Contains(session.GrantedCapabilities(), capability.FilesystemWrite) {
		t.Fatal("修改授权副本影响了真实会话")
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

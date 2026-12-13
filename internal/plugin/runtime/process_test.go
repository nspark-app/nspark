package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

func TestDecodeProcessLaunchRequest(t *testing.T) {
	t.Parallel()
	request, err := decodeProcessLaunchRequest(map[string]any{
		"version": 1, "processId": "helper", "args": []any{"--input", "a; & b"},
	})
	if err != nil || request.ProcessID != "helper" || len(request.Args) != 2 || request.Args[1] != "a; & b" {
		t.Fatalf("decode launch = %+v, %v", request, err)
	}
	for _, data := range []any{
		nil,
		map[string]any{"version": 2, "processId": "helper"},
		map[string]any{"version": 1, "processId": "../helper"},
		map[string]any{"version": 1, "processId": "helper", "pluginID": "forged"},
		map[string]any{"version": 1, "processId": "helper", "args": "shell command"},
		map[string]any{"version": 1, "processId": "helper", "args": []string{"a\x00b"}},
		map[string]any{"version": 1, "processId": "helper", "args": make([]string, processMaxArgs+1)},
		map[string]any{"version": 1, "processId": "helper", "args": []string{strings.Repeat("a", processMaxArgSize+1)}},
		map[string]any{"version": 1, "processId": "helper", "args": slices.Repeat([]string{strings.Repeat("中", processMaxArgSize)}, processMaxArgs)},
	} {
		if _, err := decodeProcessLaunchRequest(data); !errors.Is(err, ErrProcessInvalidRequest) {
			t.Errorf("invalid launch request error = %v", err)
		}
	}
}

func TestDecodeProcessWaitRequest(t *testing.T) {
	t.Parallel()
	processID, err := newProcessHandleID()
	if err != nil {
		t.Fatal(err)
	}
	request, err := decodeProcessWaitRequest(map[string]any{
		"version": 1, "processId": processID,
	})
	if err != nil || request.ProcessID == "" {
		t.Fatalf("decode wait = %+v, %v", request, err)
	}
	for _, data := range []any{
		nil,
		map[string]any{"version": 1, "processId": "helper"},
		map[string]any{"version": 1, "processId": processID, "timeoutMs": processMaxWait.Milliseconds() + 1},
		map[string]any{"version": 1, "processId": processID, "timeoutMs": -1},
		map[string]any{"version": 1, "processId": processID, "pid": 123},
		map[string]any{"version": 1, "processId": "proc_abcdefghijklmnopqrstuvwxyz"},
	} {
		if _, err := decodeProcessWaitRequest(data); !errors.Is(err, ErrProcessInvalidRequest) {
			t.Errorf("invalid wait request error = %v", err)
		}
	}
}

func TestNewProcessHandleIDMatchesWaitSchema(t *testing.T) {
	t.Parallel()
	for range 32 {
		processID, err := newProcessHandleID()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decodeProcessWaitRequest(map[string]any{"version": 1, "processId": processID}); err != nil {
			t.Fatalf("generated handle %q rejected: %v", processID, err)
		}
	}
}

func TestProcessBridgeCapabilityMethods(t *testing.T) {
	t.Parallel()
	bridge := newProcessBridge(t.Context(), t.TempDir(), nil)
	methods := bridge.methods()
	if len(methods) != 2 || methods[0] != ProcessLaunchMethod || methods[1] != ProcessWaitMethod {
		t.Fatalf("process methods = %v", methods)
	}
	bridge.close()
	bridge.close()
	select {
	case <-bridge.life.Done():
	case <-time.After(time.Second):
		t.Fatal("closing bridge did not cancel its lifecycle")
	}
}

func TestProcessQueryCapabilitySnapshot(t *testing.T) {
	for _, test := range []struct {
		name     string
		declared bool
		granted  bool
		dynamic  bool
	}{
		{name: "declared and granted", declared: true, granted: true},
		{name: "undeclared", granted: true},
		{name: "revoked", declared: true},
		{name: "dynamic search", declared: true, granted: true, dynamic: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, record, _ := sessionFixture(t, "throw new Error('test bundle must not execute');", func(record *catalog.Record) {
				if test.declared {
					record.Manifest.Capabilities = []string{capability.ProcessQuery}
				}
			})
			options := sessionOptions()
			options.GrantedCapabilities = []string{}
			if test.granted {
				options.GrantedCapabilities = []string{capability.ProcessQuery}
			}
			options.DynamicSearch = test.dynamic
			session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(session.Close)
			wantQuery := test.declared && test.granted && !test.dynamic
			if got := session.processes != nil; got != wantQuery {
				t.Fatalf("process bridge enabled = %v, want %v", got, wantQuery)
			}
			methods := session.sandbox().Capabilities.Host
			if got := slices.Contains(methods, ProcessQueryMethod); got != wantQuery {
				t.Fatalf("process.query enabled = %v, want %v", got, wantQuery)
			}
			for _, method := range []string{ProcessLaunchMethod, ProcessWaitMethod} {
				if got := slices.Contains(methods, method); got {
					t.Errorf("query-only capability unexpectedly enables %s", method)
				}
			}
		})
	}
}

func TestProcessBridgeSessionCapabilitySnapshot(t *testing.T) {
	for _, test := range []struct {
		name     string
		declared bool
		granted  bool
		dynamic  bool
		want     bool
	}{
		{name: "declared and granted", declared: true, granted: true, want: true},
		{name: "undeclared", granted: true},
		{name: "revoked", declared: true},
		{name: "dynamic search", declared: true, granted: true, dynamic: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, record, root := sessionFixture(t, "throw new Error('test bundle must not execute');", func(record *catalog.Record) {
				if test.declared {
					record.Manifest.Capabilities = []string{capability.ProcessLaunch}
				}
				record.Manifest.Processes = []manifest.Process{{ID: "helper", Path: "tools/helper.exe"}}
			})
			helperPath := filepath.Join(root, filepath.FromSlash(record.Directory), "tools", "helper.exe")
			if err := os.MkdirAll(filepath.Dir(helperPath), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(helperPath, []byte("test helper placeholder"), 0o600); err != nil {
				t.Fatal(err)
			}
			options := sessionOptions()
			options.GrantedCapabilities = []string{}
			if test.granted {
				options.GrantedCapabilities = []string{capability.ProcessLaunch}
			}
			options.DynamicSearch = test.dynamic
			session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
			if !test.declared && test.granted {
				if err != nil {
					t.Fatalf("undeclared capability should be ignored: %v", err)
				}
				t.Cleanup(session.Close)
				if session.processes != nil {
					t.Fatal("undeclared capability enabled process bridge")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(session.Close)
			if got := session.processes != nil; got != test.want {
				t.Fatalf("process bridge enabled = %v, want %v", got, test.want)
			}
			sandbox := session.sandbox()
			for _, method := range []string{ProcessLaunchMethod, ProcessWaitMethod} {
				if got := slices.Contains(sandbox.Capabilities.Host, method); got != test.want {
					t.Errorf("capability %s = %v, want %v", method, got, test.want)
				}
			}
		})
	}
}

// TestSubwindowSandboxAttachesAndDetachesProcessHost 验证插件子窗口继承进程 Host 并回收 handler。
func TestSubwindowSandboxAttachesAndDetachesProcessHost(t *testing.T) {
	processes := newProcessBridge(t.Context(), t.TempDir(), nil)
	session := &Session{
		identity:     Identity{PluginID: "dev.example.demo", InstanceID: "instance-test"},
		capabilities: []string{capability.ProcessLaunch},
		windows:      newWindowBridge("instance-test", nil),
		processes:    processes,
	}
	host := core.NewHost()
	sandbox := session.subwindowSandbox(host)
	for _, method := range []string{ProcessLaunchMethod, ProcessWaitMethod} {
		if !slices.Contains(sandbox.Capabilities.Host, method) {
			t.Errorf("subwindow host lacks process method %q", method)
		}
	}
	processes.mu.Lock()
	_, attached := processes.hosts[host]
	processes.mu.Unlock()
	if !attached {
		t.Fatal("subwindow process host is not registered")
	}
	session.detachProcessHost(host)
	processes.mu.Lock()
	_, attached = processes.hosts[host]
	processes.mu.Unlock()
	if attached {
		t.Fatal("closed subwindow process host remains registered")
	}
	processes.close()
	session.windows.close()
}

func TestSafeProcessEnvironmentExcludesSecrets(t *testing.T) {
	t.Setenv("NSPARK_PROCESS_SECRET_FIXTURE", "must not be inherited")
	temp := t.TempDir()
	t.Setenv("TEMP", temp)
	environment := safeProcessEnvironment()
	for _, entry := range environment {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains([]string{"PATH", "PATHEXT", "SYSTEMROOT", "WINDIR", "TEMP", "TMP"}, strings.ToUpper(key)) {
			t.Errorf("unexpected environment key %q", key)
		}
	}
	if !slices.Contains(environment, "TEMP="+temp) {
		t.Fatal("allowed TEMP variable was not inherited")
	}
}

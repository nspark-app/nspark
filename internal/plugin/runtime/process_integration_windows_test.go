//go:build windows && integration

package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx/bundler"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const processChildMarker = "--nspark-process-child"

const processShellArgument = "shell; & | characters remain one argument"

const processQueryChildMarker = "--nspark-process-query-child"

// TestProcessChildHelper 仅由下方集成测试启动的自制副本调用。
func TestProcessChildHelper(*testing.T) {
	marker := slices.Index(os.Args, processChildMarker)
	if marker < 0 {
		return
	}
	if marker+1 >= len(os.Args) || os.Args[marker+1] != processShellArgument {
		os.Exit(24)
	}
	workingDirectory, err := os.Getwd()
	if err != nil || filepath.Base(workingDirectory) != "data" {
		os.Exit(25)
	}
	os.Exit(23)
}

// TestProcessCloseChildHelper 仅用于验证 Session 关闭会终止自制辅助程序。
func TestProcessCloseChildHelper(*testing.T) {
	if slices.Contains(os.Args, "--nspark-process-sleep") {
		time.Sleep(10 * time.Minute)
	}
}

// TestProcessQueryChildHelper 仅由 process.query 集成测试启动的自制副本调用。
func TestProcessQueryChildHelper(*testing.T) {
	if slices.Contains(os.Args, processQueryChildMarker) {
		if slices.Contains(os.Args, "--oversized") {
			_, _ = os.Stdout.WriteString(strings.Repeat("x", processQueryMaxOutput+1))
			os.Exit(23)
		}
		_, _ = os.Stdout.Write([]byte(`{"ok":true}`))
		os.Exit(23)
	}
}

func processPluginSource(arguments []string) string {
	encoded, _ := json.Marshal(arguments)
	return fmt.Sprintf(`import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="process-result">{output()}</Text>);
(async () => {
  try {
    const launched = await host.call("process.launch", {version: 1, processId: "helper", args: %s});
    output.set(JSON.stringify({launched}));
    const finished = await host.call("process.wait", {version: 1, processId: launched.processId, timeoutMs: 10000});
    output.set(JSON.stringify({launched, finished}));
  } catch (error) {
    output.set(JSON.stringify({code: error.code, message: error.message}));
  }
})();`, encoded)
}

func processQueryPluginSource(arguments []string) string {
	encoded, _ := json.Marshal(arguments)
	return fmt.Sprintf(`import { mount, signal, Text, host } from "nsgo";
const output = signal("waiting");
mount(() => <Text testID="process-query-result">{output()}</Text>);
(async () => {
  try {
    const result = await host.call("process.query", {version: 1, processId: "helper", args: %s});
    output.set(JSON.stringify(result));
  } catch (error) {
    output.set(JSON.stringify({code: error.code, message: error.message}));
  }
})();`, encoded)
}

func processSessionFixture(t *testing.T, source string) (*install.Store, catalog.Record, string) {
	return processSessionFixtureWithCapability(t, source, capability.ProcessLaunch)
}

func processSessionFixtureWithCapability(t *testing.T, source, capabilityName string) (*install.Store, catalog.Record, string) {
	t.Helper()
	store, record, root := sessionFixture(t, compileSessionSource(t, source), func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capabilityName}
		record.Manifest.Processes = []manifest.Process{{ID: "helper", Path: "tools/helper.exe", WorkingDirectory: "data"}}
	})
	helperPath := filepath.Join(root, filepath.FromSlash(record.Directory), "tools", "helper.exe")
	if err := os.MkdirAll(filepath.Dir(helperPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, filepath.FromSlash(record.Directory), "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	currentExecutable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(currentExecutable)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(helperPath, data, 0o700); err != nil {
		t.Fatal(err)
	}
	return store, record, root
}

func playgroundProcessSession(t *testing.T) *Session {
	t.Helper()
	project := os.Getenv("NSPARK_EXAMPLE_PROJECT")
	if project == "" {
		t.Skip("需用 NSPARK_EXAMPLE_PROJECT 指定本地插件测试台源码目录")
	}
	source, err := bundler.Compile(os.DirFS(project), "src/main.tsx")
	if err != nil {
		t.Fatal(err)
	}
	store, record, root := sessionFixture(t, source, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.ProcessLaunch}
		record.Manifest.Processes = []manifest.Process{{ID: "calculator", Path: "tools/calculator.exe"}}
	})
	helperPath := filepath.Join(root, filepath.FromSlash(record.Directory), "tools", "calculator.exe")
	if err := os.MkdirAll(filepath.Dir(helperPath), 0o700); err != nil {
		t.Fatal(err)
	}
	build := exec.CommandContext(t.Context(), "go", "build", "-o", helperPath, filepath.Join(project, "tools", "calculator.go"))
	build.Dir = project
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("构建示例计算器辅助程序失败: %v\n%s", err, output)
	}
	return newFixtureSession(t, t.Context(), store, record)
}

func TestProcessHostQueriesRegisteredHelper(t *testing.T) {
	arguments := []string{"-test.run=^TestProcessQueryChildHelper$", "--", processQueryChildMarker}
	store, record, _ := processSessionFixtureWithCapability(t, processQueryPluginSource(arguments), capability.ProcessQuery)
	session := newFixtureSession(t, t.Context(), store, record)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(15*time.Second, func() bool {
		return strings.Contains(app.Find("id:process-query-result").Text, `"stdout"`)
	})
	var result processQueryResponse
	if err := json.Unmarshal([]byte(app.Find("id:process-query-result").Text), &result); err != nil {
		t.Fatal(err)
	}
	if result.Version != ProcessVersion || result.Stdout != `{"ok":true}` || result.ExitCode != 23 {
		t.Fatalf("process.query result = %+v", result)
	}
	methods := session.sandbox().Capabilities.Host
	if !slices.Contains(methods, ProcessQueryMethod) || slices.Contains(methods, ProcessLaunchMethod) || slices.Contains(methods, ProcessWaitMethod) {
		t.Fatalf("query-only host methods = %v", methods)
	}
}

func TestProcessQueryRejectsOversizedOutputOnNonzeroExit(t *testing.T) {
	arguments := []string{"-test.run=^TestProcessQueryChildHelper$", "--", processQueryChildMarker, "--oversized"}
	source := strings.Replace(processQueryPluginSource(arguments), "JSON.stringify(result)", `"accepted"`, 1)
	store, record, _ := processSessionFixtureWithCapability(t, source, capability.ProcessQuery)
	session := newFixtureSession(t, t.Context(), store, record)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(15*time.Second, func() bool {
		text := app.Find("id:process-query-result").Text
		return text != "" && text != "waiting"
	})
	if text := app.Find("id:process-query-result").Text; !strings.Contains(text, ProcessFailedCode) {
		t.Fatalf("oversized query result = %q, want %s", text, ProcessFailedCode)
	}
}

func TestProcessPendingGrantGatesDeclaredOperations(t *testing.T) {
	tests := []struct {
		name         string
		capability   string
		code         string
		resultTestID string
		waitFor      string
		decision     CapabilityDecision
		allowed      bool
		check        func(*testing.T, string)
	}{
		{
			name: "launch granted", capability: capability.ProcessLaunch,
			code: processPluginSource([]string{
				"-test.run=^TestProcessChildHelper$", "--", processChildMarker, processShellArgument,
			}),
			resultTestID: "process-result", waitFor: `"finished"`,
			decision: CapabilityGranted, allowed: true,
			check: func(test *testing.T, result string) {
				var response struct {
					Finished struct {
						ExitCode int `json:"exitCode"`
					} `json:"finished"`
				}
				if err := json.Unmarshal([]byte(result), &response); err != nil || response.Finished.ExitCode != 23 {
					test.Fatalf("process.launch result = %q, %v", result, err)
				}
			},
		},
		{
			name: "query granted", capability: capability.ProcessQuery,
			code: processQueryPluginSource([]string{
				"-test.run=^TestProcessQueryChildHelper$", "--", processQueryChildMarker,
			}),
			resultTestID: "process-query-result", waitFor: `"stdout"`,
			decision: CapabilityGranted, allowed: true,
			check: func(test *testing.T, result string) {
				var response processQueryResponse
				if err := json.Unmarshal([]byte(result), &response); err != nil || response.Stdout != `{"ok":true}` {
					test.Fatalf("process.query result = %q, %v", result, err)
				}
			},
		},
		{
			name: "launch denied", capability: capability.ProcessLaunch,
			code: processPluginSource([]string{
				"-test.run=^TestProcessChildHelper$", "--", processChildMarker, processShellArgument,
			}),
			resultTestID: "process-result", waitFor: `"code"`, decision: CapabilityDenied,
			check: func(test *testing.T, result string) {
				if !strings.Contains(result, `"code":"EACCES"`) {
					test.Fatalf("denied process.launch result = %q", result)
				}
			},
		},
		{
			name: "query denied", capability: capability.ProcessQuery,
			code: processQueryPluginSource([]string{
				"-test.run=^TestProcessQueryChildHelper$", "--", processQueryChildMarker,
			}),
			resultTestID: "process-query-result", waitFor: `"code"`, decision: CapabilityDenied,
			check: func(test *testing.T, result string) {
				if !strings.Contains(result, `"code":"EACCES"`) {
					test.Fatalf("denied process.query result = %q", result)
				}
			},
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(test *testing.T) {
			store, record, _ := processSessionFixtureWithCapability(test, testCase.code, testCase.capability)
			options := sessionOptions()
			options.GrantedCapabilities = []string{}
			options.PendingCapabilities = []string{testCase.capability}
			var confirmations atomic.Int32
			options.ConfirmCapability = func(_ context.Context, identity Identity, name string, version uint64) (CapabilityDecision, error) {
				confirmations.Add(1)
				if identity.PluginID != record.Manifest.ID || name != testCase.capability || version != 0 {
					test.Errorf("confirmation identity = %+v, capability = %q, policy = %d", identity, name, version)
				}
				return testCase.decision, nil
			}
			session, err := New(test.Context(), store, record.Manifest.ID, record.TransactionID, options)
			if err != nil {
				test.Fatal(err)
			}
			test.Cleanup(session.Close)
			app := nsgotest.Start(test, func(cx *core.Scope) core.Node {
				node, err := session.Mount(cx)
				if err != nil {
					panic(err)
				}
				return node
			})
			app.WaitUntil(15*time.Second, func() bool {
				return strings.Contains(app.Find("id:"+testCase.resultTestID).Text, testCase.waitFor)
			})
			result := app.Find("id:" + testCase.resultTestID).Text
			testCase.check(test, result)
			if got := confirmations.Load(); got != 1 {
				test.Fatalf("permission confirmation called %d times, want one", got)
			}
			session.mu.Lock()
			granted := slices.Clone(session.capabilities)
			session.mu.Unlock()
			if slices.Contains(granted, testCase.capability) != testCase.allowed {
				test.Fatalf("session capabilities = %v, allowed=%v", granted, testCase.allowed)
			}
		})
	}
}

func TestProcessHostLaunchesAndWaitsWithoutShell(t *testing.T) {
	arguments := []string{
		"-test.run=^TestProcessChildHelper$", "--", processChildMarker, processShellArgument,
	}
	store, record, _ := processSessionFixture(t, processPluginSource(arguments))
	session := newFixtureSession(t, t.Context(), store, record)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(15*time.Second, func() bool {
		return strings.Contains(app.Find("id:process-result").Text, `"finished"`)
	})
	var result struct {
		Code     string `json:"code"`
		Launched struct {
			ProcessID string `json:"processId"`
			PID       int    `json:"pid"`
		} `json:"launched"`
		Finished struct {
			ProcessID string `json:"processId"`
			Exited    bool   `json:"exited"`
			ExitCode  int    `json:"exitCode"`
		} `json:"finished"`
	}
	if err := json.Unmarshal([]byte(app.Find("id:process-result").Text), &result); err != nil {
		t.Fatal(err)
	}
	if result.Code != "" || result.Launched.PID <= 0 || !strings.HasPrefix(result.Launched.ProcessID, "proc_") {
		t.Fatalf("process launch result = %+v", result)
	}
	if result.Finished.ProcessID != result.Launched.ProcessID || !result.Finished.Exited || result.Finished.ExitCode != 23 {
		t.Fatalf("process wait result = %+v", result.Finished)
	}
}

func TestProcessHostStopsChildOnSessionClose(t *testing.T) {
	arguments := []string{"-test.run=^TestProcessCloseChildHelper$", "--", "--nspark-process-sleep"}
	store, record, _ := processSessionFixture(t, processPluginSource(arguments))
	session := newFixtureSession(t, t.Context(), store, record)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(10*time.Second, func() bool {
		return strings.Contains(app.Find("id:process-result").Text, `"launched"`)
	})
	bridge := session.processes
	bridge.mu.Lock()
	var child *managedProcess
	for _, process := range bridge.processes {
		child = process
		break
	}
	bridge.mu.Unlock()
	if child == nil {
		t.Fatal("launched child is not registered")
	}

	closed := make(chan struct{})
	go func() {
		session.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Session.Close did not stop the helper")
	}
	app.WaitUntil(3*time.Second, func() bool { return sessionDone(session) })
	waitSessionClosed(t, session)
	select {
	case <-child.done:
	case <-time.After(time.Second):
		t.Fatal("helper process was not reaped")
	}
	if child.cmd.ProcessState == nil || child.cmd.ProcessState.Success() {
		t.Fatalf("helper remained running after Session close: %+v", child.cmd.ProcessState)
	}
}

func TestPlaygroundProcessDemo(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生进程启动")
	}
	session := playgroundProcessSession(t)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	}, nsgotest.Size(800, 620))
	app.WaitFor("id:title-search-card", 5*time.Second)
	app.ScrollIntoView("id:process-card")
	app.Press("id:run-helper-process")
	app.WaitUntil(15*time.Second, func() bool {
		return strings.HasPrefix(app.FindMounted("id:process-status").Text, "验证成功：12 + 30 = 42")
	})
	status := app.FindMounted("id:process-status").Text
	if !strings.HasPrefix(status, "验证成功：12 + 30 = 42（PID ") || !strings.HasSuffix(status, "）") {
		t.Fatalf("示例辅助程序结果 = %q", status)
	}
}

//go:build integration

package app

import (
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/plugin/project"
	pluginruntime "github.com/nspark-dev/nspark/internal/plugin/runtime"
)

// CLI 新生成的权限示例先打包并安装到临时 Store，再以正式 Session 运行。
func TestGeneratedDeveloperExamplesRunInInstalledSessions(test *testing.T) {
	requireWindowsStore(test)
	// 同一原生测试进程只启动一次窗口宿主，避免跨窗口线程复用绘制设备。
	var native *runnerHarness
	if nsgotest.Target() != "" {
		native = startRunnerHarness(test, time.Minute, nil)
	}

	for _, example := range []struct {
		name       string
		source     string
		permission string
		denied     bool
	}{
		{name: "storage", permission: capability.Storage},
		{name: "resource", permission: capability.Resource},
		{name: "file-read", permission: capability.FilesystemRead},
		{name: "file-write", permission: capability.FilesystemWrite},
		{name: "background", permission: capability.BackgroundRunning},
		{name: "background-denied", source: "background", permission: capability.BackgroundRunning, denied: true},
		{name: "network", permission: capability.Network},
		{name: "open-url", permission: capability.OpenURL},
		{name: "window", permission: capability.WindowCreateManage},
	} {
		test.Run(example.name, func(test *testing.T) {
			source := example.source
			if source == "" {
				source = example.name
			}
			if source == "open-url" && nsgotest.Target() != "" {
				test.Skip("仅无头模式拦截链接，原生模式会启动系统浏览器")
			}
			if source == "window" && nsgotest.Target() != "windows" {
				test.Skip("需要 NSGo Windows 原生窗口")
			}
			projectDir := filepath.Join(test.TempDir(), "project")
			manifest, err := project.Create(test.Context(), projectDir, project.CreateOptions{
				ID: runnerTestID, Name: "开发示例", HostAPIVersion: project.SupportedHostAPIVersion,
				NSGoVersion: project.SupportedNSGoVersion, Version: "0.1.0", Example: source,
			})
			if err != nil {
				test.Fatal(err)
			}
			policy := installflow.DefaultPolicy()
			policy.Host.Capabilities = capability.Supported()
			archive := filepath.Join(test.TempDir(), "example.nspp")
			packOptions := project.PackOptions{Policy: policy}
			if source == "resource" {
				packOptions.Resources = []string{"assets/example.txt"}
			}
			if _, err := project.Pack(test.Context(), projectDir, archive, packOptions); err != nil {
				test.Fatal(err)
			}
			root := test.TempDir()
			store, err := install.OpenStore(test.Context(), root)
			if err != nil {
				test.Fatal(err)
			}
			test.Cleanup(func() {
				if err := store.Close(); err != nil {
					test.Error(err)
				}
			})
			installSession, err := install.PrepareSession(test.Context(), store, archive, policy)
			if err != nil {
				test.Fatal(err)
			}
			installed, err := installSession.Confirm(test.Context())
			if err != nil {
				test.Fatal(err)
			}
			if err := installSession.Close(); err != nil {
				test.Fatal(err)
			}
			if len(manifest.Capabilities) != 1 || manifest.Capabilities[0] != example.permission {
				test.Fatalf("生成清单 capabilities = %v", manifest.Capabilities)
			}
			grants := []string{example.permission}
			if example.denied {
				grants = []string{}
			}
			session, err := pluginruntime.New(test.Context(), store, installed.Record.Manifest.ID,
				installed.Record.TransactionID, pluginruntime.Options{
					ManifestBytes: policy.ManifestBytes, BundleBytes: policy.Limits.FileBytes,
					GrantedCapabilities: grants, Storage: store,
				})
			if err != nil {
				test.Fatal(err)
			}
			test.Cleanup(session.Close)

			runnerSession := pluginSession(session)
			var requests atomic.Int32
			if source == "network" {
				runnerSession = pluginSessionWithFetcher{
					pluginSession: session,
					fetcher: func(request *http.Request) (*http.Response, error) {
						requests.Add(1)
						if request.Method != http.MethodGet || request.URL.String() != "https://example.com/" {
							return nil, errors.New("unexpected generated network request")
						}
						return &http.Response{
							Status: "204 No Content", StatusCode: http.StatusNoContent,
							Request: request, Header: make(http.Header),
							Body: io.NopCloser(strings.NewReader("")),
						}, nil
					},
				}
			}
			harness := native
			if harness == nil {
				// 无头图的所有者是当前子测试所在的 goroutine。
				harness = startRunnerHarness(test, time.Minute, nil)
			}
			harness.sessions <- runnerSession
			harness.open(test)
			// 在子测试上下文取消前释放正文和子窗口，断言失败也要清理共享宿主。
			defer func() {
				harness.app.Post(harness.runner.Exit)
				harness.surface.WaitFor("id:launcher-query", 3*time.Second)
				harness.app.WaitUntil(3*time.Second, func() bool { return session.State().Phase == pluginruntime.PhaseClosed })
			}()
			harness.surface.WaitFor("id:example-action", 5*time.Second)
			switch source {
			case "storage":
				verifyGeneratedStorage(test, harness)
			case "resource":
				verifyGeneratedResource(test, harness)
			case "file-read":
				verifyGeneratedFileRead(test, harness)
			case "file-write":
				verifyGeneratedFileWrite(test, harness)
			case "background":
				verifyGeneratedBackgroundTimer(test, harness, example.denied)
			case "network":
				verifyGeneratedNetwork(test, harness)
				if got := requests.Load(); got != 1 {
					test.Fatalf("network example fetch count = %d, want 1", got)
				}
			case "open-url":
				verifyGeneratedOpenURL(test, harness)
			case "window":
				verifyGeneratedWindow(test, harness)
			}
		})
	}
}

func verifyGeneratedResource(test *testing.T, harness *runnerHarness) {
	test.Helper()
	harness.surface.Press("id:example-action")
	harness.app.WaitUntil(5*time.Second, func() bool {
		return strings.Contains(harness.surface.Find("id:example-status").Text, "已读取包内资源，共 ")
	})
}

// pluginSessionWithFetcher 为单个示例会话注入隔离网络响应。
type pluginSessionWithFetcher struct {
	pluginSession
	fetcher tsx.Fetcher
}

func (session pluginSessionWithFetcher) Mount(cx *core.Scope) (core.Node, error) {
	var node core.Node
	var mountErr error
	wrappedMount := tsx.WithFetcher(func(scope *core.Scope) core.Node {
		node, mountErr = session.pluginSession.Mount(scope)
		return node
	}, session.fetcher)
	wrappedMount(cx)
	return node, mountErr
}

func verifyGeneratedStorage(test *testing.T, harness *runnerHarness) {
	test.Helper()
	for count := 1; count <= 2; count++ {
		want := "已保存计数 " + strconv.Itoa(count)
		harness.surface.Press("id:example-action")
		harness.app.WaitUntil(5*time.Second, func() bool {
			return harness.surface.Find("id:example-status").Text == want
		})
	}
}

func verifyGeneratedFileRead(test *testing.T, harness *runnerHarness) {
	test.Helper()
	inputPath := filepath.Join(test.TempDir(), "read-example.txt")
	content := "NSpark 读取示例\n"
	if err := os.WriteFile(inputPath, []byte(content), 0o600); err != nil {
		test.Fatal(err)
	}
	harness.surface.Type("label:测试文件路径", inputPath)
	harness.surface.Press("id:example-action")
	want := "读取完成，共 " + strconv.Itoa(len(content)) + " 字节"
	harness.app.WaitUntil(5*time.Second, func() bool {
		return harness.surface.Find("id:example-status").Text == want
	})
}

func verifyGeneratedFileWrite(test *testing.T, harness *runnerHarness) {
	test.Helper()
	outputDir := test.TempDir()
	harness.surface.Type("id:example-directory", outputDir)
	harness.surface.Press("id:example-action")
	harness.app.WaitUntil(5*time.Second, func() bool {
		return strings.Contains(harness.surface.Find("id:example-status").Text, "已写入 nspark-example-")
	})
	fields := strings.Fields(harness.surface.Find("id:example-status").Text)
	if len(fields) != 4 {
		test.Fatalf("文件写入示例状态 = %q", harness.surface.Find("id:example-status").Text)
	}
	filename := strings.TrimSuffix(fields[1], "，共")
	if !strings.HasSuffix(filename, ".txt") {
		test.Fatalf("文件写入示例状态 = %q", harness.surface.Find("id:example-status").Text)
	}
	data, err := os.ReadFile(filepath.Join(outputDir, filename))
	if err != nil || string(data) != "NSpark 写入示例\n" {
		test.Fatalf("生成的测试文件 = %q, %v", data, err)
	}
}

func verifyGeneratedBackgroundTimer(test *testing.T, harness *runnerHarness, denied bool) {
	test.Helper()
	harness.surface.Press("id:example-action")
	harness.app.Advance(1100 * time.Millisecond)
	beforeHide := harness.surface.Find("id:example-status").Text
	if !strings.HasPrefix(beforeHide, "计时次数 ") || beforeHide == "计时次数 0" {
		test.Fatalf("计时器启动后未变化：%q", beforeHide)
	}
	previous := beforeHide
	harness.setVisible(test, false)
	harness.app.Advance(2100 * time.Millisecond)
	duringHide := harness.surface.Find("id:example-status").Text
	if denied {
		if duringHide != previous {
			test.Fatalf("未授权的后台计时在隐藏期仍继续：%q → %q", previous, duringHide)
		}
		harness.setVisible(test, true)
		harness.app.Advance(time.Second)
		resumed := harness.surface.Find("id:example-status").Text
		if resumed == duringHide {
			test.Fatalf("恢复显示后后台计时未从剩余时间继续：%q", resumed)
		}
		harness.surface.Press("id:example-action")
		harness.app.Advance(2 * time.Second)
		if got := harness.surface.Find("id:example-status").Text; got != resumed {
			test.Fatalf("停止按钮后计时仍在运行：%q → %q", resumed, got)
		}
		return
	}
	if duringHide == previous {
		test.Fatalf("已授权的后台计时未在隐藏期继续：%q", duringHide)
	}
	harness.setVisible(test, true)
	harness.surface.Press("id:example-action")
	harness.app.Advance(2 * time.Second)
	if got := harness.surface.Find("id:example-status").Text; got != duringHide {
		test.Fatalf("停止按钮后计时仍在运行：%q → %q", duringHide, got)
	}
}

func verifyGeneratedNetwork(test *testing.T, harness *runnerHarness) {
	test.Helper()
	harness.surface.Press("id:example-action")
	harness.app.WaitUntil(5*time.Second, func() bool {
		return harness.surface.Find("id:example-status").Text == "HTTP 204"
	})
}

func verifyGeneratedOpenURL(test *testing.T, harness *runnerHarness) {
	test.Helper()
	harness.surface.Press("id:example-action")
	harness.app.WaitUntil(5*time.Second, func() bool {
		return harness.surface.Find("id:example-status").Text == "已交给浏览器打开"
	})
	if got := harness.app.OpenedURLs; len(got) != 1 || got[0] != "https://example.com/" {
		test.Fatalf("打开链接示例 URLs = %v", got)
	}
}

func verifyGeneratedWindow(test *testing.T, harness *runnerHarness) {
	test.Helper()
	harness.surface.Press("id:example-action")
	harness.app.WaitUntil(5*time.Second, func() bool {
		return harness.surface.Find("id:example-status").Text == "已创建子窗口"
	})
	child := harness.app.Surface("title:示例子窗口")
	child.WaitFor("text:关闭此窗口可返回插件。", 5*time.Second)
	if state := child.WindowState(); !state.Visible {
		test.Fatalf("生成示例子窗口不可见：%+v", state)
	}
}

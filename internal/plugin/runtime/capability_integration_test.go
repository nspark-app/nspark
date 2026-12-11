//go:build integration

package runtime

import (
	"encoding/json/v2"
	"io"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

// capabilityPluginSource 依次尝试网络请求与三种链接，输出各次调用的结果码。
// https/mailto 应交给系统处理程序，file 必须由运行时按 scheme 拒绝。
const capabilityPluginSource = `import { mount, signal, Text, openUrl } from "nsgo";
const out = signal("waiting");
mount(() => <Text testID="capability-result">{out}</Text>);
(async () => {
  const results = {};
  const attempt = async (name, fn) => {
    try { results[name] = String(await fn()); } catch (e) {
      results[name] = e.code ? e.code + " " + (e.permission ?? "") : e.name + ": " + e.message;
    }
  };
  await attempt("fetch", async () => (await fetch("https://allowed.example/data")).text());
  await attempt("https", () => openUrl("https://example.com/page"));
  await attempt("mailto", () => openUrl("mailto:a@example.com"));
  await attempt("file", () => openUrl("file:///C:/Windows/win.ini"));
  out.set(JSON.stringify(results));
})().catch(e => out.set(JSON.stringify({unexpected: e.name + ": " + e.message})));`

// capabilityOutcome 读取插件写入的结果表。
func capabilityOutcome(t *testing.T, app *nsgotest.App) map[string]string {
	t.Helper()
	var got map[string]string
	if err := json.Unmarshal([]byte(app.Find("id:capability-result").Text), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// TestSessionNetworkAndOpenURLGranted 验证声明并授予 network、system.openURL 后，
// fetch 走宿主 fetcher，http/mailto 交给系统处理，file 仍按 scheme 拒绝。
func TestSessionNetworkAndOpenURLGranted(t *testing.T) {
	code := compileSessionSource(t, capabilityPluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Network, capability.OpenURL}
	})
	s := newFixtureSession(t, t.Context(), store, record)

	var requests atomic.Int32
	app := nsgotest.Start(t, tsx.WithFetcher(func(cx *core.Scope) core.Node {
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	}, func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		return &http.Response{
			Status: "200 OK", StatusCode: http.StatusOK, Request: req,
			Header: http.Header{"Content-Type": []string{"text/plain"}},
			Body:   io.NopCloser(strings.NewReader("payload:" + req.URL.Host)),
		}, nil
	}))
	app.WaitUntil(3*time.Second, func() bool { return app.Find("id:capability-result").Text != "" })

	want := map[string]string{
		"fetch":  "payload:allowed.example",
		"https":  "true",
		"mailto": "true",
		"file":   core.CodeAccessDenied + " openUrl",
	}
	if got := capabilityOutcome(t, app); !reflect.DeepEqual(got, want) {
		t.Fatalf("capability outcomes = %#v; want %#v", got, want)
	}
	if requests.Load() != 1 {
		t.Fatalf("fetcher calls = %d; want 1", requests.Load())
	}
	if opened := strings.Join(app.OpenedURLs, " "); opened != "https://example.com/page mailto:a@example.com" {
		t.Fatalf("opened URLs = %q", opened)
	}
	if s.State().Phase != PhaseRunning {
		t.Fatalf("被拒绝的 file 链接结束了会话：%+v", s.State())
	}
}

// TestSessionNetworkAndOpenURLRevoked 验证声明但未授予能力时，网络与链接调用都被拒绝，
// 且请求不会到达宿主 fetcher 或系统处理程序。
func TestSessionNetworkAndOpenURLRevoked(t *testing.T) {
	code := compileSessionSource(t, capabilityPluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Network, capability.OpenURL}
	})
	options := sessionOptions()
	options.GrantedCapabilities = []string{}
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)

	var requests atomic.Int32
	app := nsgotest.Start(t, tsx.WithFetcher(func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	}, func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, io.ErrUnexpectedEOF
	}))
	app.WaitUntil(3*time.Second, func() bool { return app.Find("id:capability-result").Text != "" })

	want := map[string]string{
		"fetch":  core.CodeAccessDenied + " network",
		"https":  core.CodeAccessDenied + " openUrl",
		"mailto": core.CodeAccessDenied + " openUrl",
		"file":   core.CodeAccessDenied + " openUrl",
	}
	if got := capabilityOutcome(t, app); !reflect.DeepEqual(got, want) {
		t.Fatalf("capability outcomes = %#v; want %#v", got, want)
	}
	if requests.Load() != 0 || len(app.OpenedURLs) != 0 {
		t.Fatalf("撤销后仍触达网络/系统：requests=%d urls=%v", requests.Load(), app.OpenedURLs)
	}
}

// TestSessionDynamicSearchStaysCapabilityFree 验证动态搜索隐藏会话即使清单声明了
// network 与 system.openURL，也不会放行任何服务能力。
func TestSessionDynamicSearchStaysCapabilityFree(t *testing.T) {
	code := compileSessionSource(t, capabilityPluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Network, capability.OpenURL}
	})
	options := sessionOptions()
	options.DynamicSearch = true
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)

	var requests atomic.Int32
	app := nsgotest.Start(t, tsx.WithFetcher(func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	}, func(*http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, io.ErrUnexpectedEOF
	}))
	app.WaitUntil(3*time.Second, func() bool { return app.Find("id:capability-result").Text != "" })

	want := map[string]string{
		"fetch":  core.CodeAccessDenied + " network",
		"https":  core.CodeAccessDenied + " openUrl",
		"mailto": core.CodeAccessDenied + " openUrl",
		"file":   core.CodeAccessDenied + " openUrl",
	}
	if got := capabilityOutcome(t, app); !reflect.DeepEqual(got, want) {
		t.Fatalf("capability outcomes = %#v; want %#v", got, want)
	}
	if requests.Load() != 0 || len(app.OpenedURLs) != 0 {
		t.Fatalf("动态会话触达网络/系统：requests=%d urls=%v", requests.Load(), app.OpenedURLs)
	}
}

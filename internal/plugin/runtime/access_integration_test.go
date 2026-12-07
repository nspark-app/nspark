//go:build integration

package runtime

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"
)

// TestSessionExplicitServiceDenials 只验证 NSGo 受控服务，不宣称无能力等于无副作用。
// 网络路径使用纯内存 fetcher；Storage/Secrets 只预置隔离的测试数据。
func TestSessionExplicitServiceDenials(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, Storage, Secrets, Clipboard, Image, host } from "nsgo";
const output = signal("");
mount(() => <Text testID="access-result">{output}</Text>);
const how = e => e.code ? e.code + " " + (e.permission ?? "") : e.name + ": " + e.message;
(async () => {
  const results = {};
  const attempt = async (name, fn) => {
    try { results[name] = String(await fn()); } catch(e) { results[name] = how(e); }
  };
  await attempt("network", () => fetch("https://blocked.invalid/never-sent"));
  await attempt("remoteImage", () => Image.getSize("https://blocked.invalid/never-sent.png"));
  await attempt("clipboard", () => Clipboard.readText());
  await attempt("secretsGet", () => Secrets.get("sentinel"));
  await attempt("secretsSet", () => Secrets.set("sentinel", "changed"));
  await attempt("secretsDelete", () => Secrets.delete("sentinel"));
  for (const [name, args] of [
    ["getItem", ["sentinel"]], ["setItem", ["sentinel", "changed"]],
    ["removeItem", ["sentinel"]], ["keys", []], ["clear", []]
  ]) await attempt("storage-" + name, () => Storage[name](...args));
  await attempt("hostAvailable", () => host.available());
  await attempt("hostCall", () => host.call("fixture-private", {pluginID: "forged", instanceID: "forged"}));
  await attempt("hostParams", () => JSON.stringify(host.params));
  await attempt("data", async () => (await fetch("data:,local-memory")).text());
  require("nsgo:rt").registerAsset("asset:/fixture-own.txt", "data:,bundle-memory");
  await attempt("ownAsset", async () => (await fetch("asset:/fixture-own.txt")).text());
  await attempt("missingFetchAsset", () => fetch("asset:/fixture-missing.txt"));
  // 仅观察默认导出，不创建 WebView、不加载外部媒体、也不调用字体注册。
  results.webViewExport = typeof require("nsgo").WebView;
  results.fontExport = typeof require("nsgo:rt").registerFont;
  results.xhr = typeof XMLHttpRequest;
  results.webSocket = typeof WebSocket;
  results.eventSource = typeof EventSource;
  output.set(JSON.stringify(results));
})().catch(e => output.set(JSON.stringify({unexpected: how(e)})));`)
	store, record, _ := sessionFixture(t, code, nil)
	s := newFixtureSession(t, t.Context(), store, record)
	identity := s.Identity()
	var requests, hostCalls atomic.Int32
	parentHost := core.NewHost()
	if err := parentHost.SetParams(map[string]any{"sentinel": "private-host-value"}); err != nil {
		t.Fatal(err)
	}
	parentHost.Handle("fixture-private", func(call *core.HostCall) {
		hostCalls.Add(1)
		call.Resolve("must-not-reach")
	})
	var pluginStorage core.Storage
	var seedErr error
	app := nsgotest.Start(t, tsx.WithFetcher(func(cx *core.Scope) core.Node {
		seed := cx.Child()
		seed.Run(func() {
			seed.ProvideStorage(sessionTestID, 1<<20)
			pluginStorage = seed.Storage()
			seedErr = pluginStorage.SetItem("sentinel", "private-plugin-value")
		})
		node, err := s.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	}, func(req *http.Request) (*http.Response, error) {
		requests.Add(1)
		return nil, fmt.Errorf("controlled fetcher must not be called")
	}), nsgotest.Host(parentHost),
		nsgotest.Storage(map[string]string{"sentinel": "private-host-value"}),
		nsgotest.Secrets(map[string]string{"sentinel": "private-secret-value"}))
	if seedErr != nil {
		t.Fatal(seedErr)
	}
	app.WaitUntil(3*time.Second, func() bool { return app.Find("id:access-result").Text != "" })
	var got map[string]string
	if err := json.Unmarshal([]byte(app.Find("id:access-result").Text), &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"network": "ERR_ACCESS_DENIED network", "remoteImage": "ERR_ACCESS_DENIED network",
		"clipboard":  "ERR_ACCESS_DENIED clipboard",
		"secretsGet": "ERR_ACCESS_DENIED secrets", "secretsSet": "ERR_ACCESS_DENIED secrets",
		"secretsDelete": "ERR_ACCESS_DENIED secrets", "hostAvailable": "false",
		"hostCall": "ERR_FEATURE_UNAVAILABLE_ON_PLATFORM ", "hostParams": "{}",
		"data": "local-memory", "ownAsset": "bundle-memory",
		"missingFetchAsset": "TypeError: fetch: no asset asset:/fixture-missing.txt",
		"webViewExport":     "function", "fontExport": "function",
		"xhr": "undefined", "webSocket": "undefined", "eventSource": "undefined",
	}
	for _, name := range []string{"getItem", "setItem", "removeItem", "keys", "clear"} {
		want["storage-"+name] = "Error: tsx: Storage is disabled for this sandbox"
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("service outcomes = %#v; want %#v", got, want)
	}
	if requests.Load() != 0 || hostCalls.Load() != 0 || s.Identity() != identity {
		t.Fatalf("refused calls reached host/network or changed identity: %d, %d", requests.Load(), hostCalls.Load())
	}
	var hostValue, pluginValue string
	var hostFound, pluginFound bool
	app.Post(func() {
		hostValue, hostFound = app.Storage().GetItem("sentinel")
		pluginValue, pluginFound = pluginStorage.GetItem("sentinel")
	})
	app.Settle()
	if !hostFound || hostValue != "private-host-value" || !pluginFound || pluginValue != "private-plugin-value" {
		t.Fatalf("disabled storage changed host/plugin data: %q, %q", hostValue, pluginValue)
	}
	if s.State().Phase != PhaseRunning {
		t.Fatalf("handled denials stopped session: %+v", s.State())
	}
	s.Close()
	app.WaitUntil(time.Second, func() bool { return sessionDone(s) })
}

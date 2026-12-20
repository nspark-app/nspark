//go:build integration

package runtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"golang.org/x/net/websocket"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

func TestDecodeWebsocketConnectRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		data any
		want bool
	}{
		{name: "valid websocket", data: map[string]any{"version": 1, "url": "ws://example.test/socket", "protocols": []string{"json"}}, want: true},
		{name: "valid secure websocket", data: map[string]any{"version": 1, "url": "wss://example.test/socket", "origin": "https://app.example.test"}, want: true},
		{name: "reject http", data: map[string]any{"version": 1, "url": "http://example.test/socket"}},
		{name: "reject credentials", data: map[string]any{"version": 1, "url": "ws://user:" + "pass" + "@example.test/socket"}},
		{name: "reject fragment", data: map[string]any{"version": 1, "url": "ws://example.test/socket#fragment"}},
		{name: "reject bad origin", data: map[string]any{"version": 1, "url": "ws://example.test/socket", "origin": "file:///private"}},
		{name: "reject unknown member", data: map[string]any{"version": 1, "url": "ws://example.test/socket", "headers": map[string]string{"Authorization": "secret"}}},
		{name: "reject bad protocol", data: map[string]any{"version": 1, "url": "ws://example.test/socket", "protocols": []string{"bad protocol"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := decodeWebsocketConnectRequest(tc.data)
			if (err == nil) != tc.want {
				t.Fatalf("decode error = %v, want valid=%v", err, tc.want)
			}
		})
	}
}

func TestWebsocketHostConnectSendReceiveAndClose(t *testing.T) {
	server := httptest.NewServer(websocket.Handler(func(conn *websocket.Conn) {
		for {
			var text string
			if err := websocket.Message.Receive(conn, &text); err != nil {
				return
			}
			if err := websocket.Message.Send(conn, "echo:"+text); err != nil {
				return
			}
		}
	}))
	defer server.Close()
	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/socket"
	source := `import { mount, signal, Text, host } from "nsgo";
const result = signal("waiting");
mount(() => <Text testID="websocket-result">{result()}</Text>);
host.on("websocket.event", event => {
  if (event.type === "message") result.set(event.data);
});
(async () => {
  try {
    await host.call("websocket.connect", {version: 1, url: "` + wsURL + `"});
    await host.call("websocket.send", {version: 1, data: "native ctool"});
  } catch (error) { result.set(JSON.stringify({code: error.code, message: error.message})); }
})();`
	code := compileSessionSource(t, source)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Network}
	})
	session := newFixtureSession(t, t.Context(), store, record)
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	app.WaitUntil(5*time.Second, func() bool { return app.Find("id:websocket-result").Text == "echo:native ctool" })
	if got := app.Find("id:websocket-result").Text; got != "echo:native ctool" {
		t.Fatalf("WebSocket reply = %q", got)
	}
	session.Close()
	app.Settle()
	select {
	case <-session.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("WebSocket session did not close")
	}
}

func TestWebsocketCapabilityIsNetworkBound(t *testing.T) {
	for _, granted := range [][]string{nil, {}, {capability.Network}} {
		session := &Session{capabilities: granted}
		if slices.Contains(granted, capability.Network) {
			session.websocket = newWebsocketBridge(context.Background())
			defer session.websocket.close()
		}
		if slices.Contains(session.sandbox().Capabilities.Host, websocketConnectMethod) != slices.Contains(granted, capability.Network) {
			t.Fatalf("WebSocket methods do not follow network grant: %v", granted)
		}
	}
}

func TestWebsocketPendingConnectCanceledWhenViewCloses(t *testing.T) {
	for _, operation := range []string{"detach", "close request", "session close"} {
		t.Run(operation, func(t *testing.T) {
			started := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				close(started)
				<-r.Context().Done()
			}))
			defer server.Close()
			bridge := newWebsocketBridge(t.Context())
			defer bridge.close()
			host := core.NewHost()
			bridge.attach(host)
			bridge.handleConnect(host, &core.HostCall{Data: map[string]any{
				"version": 1, "url": "ws" + strings.TrimPrefix(server.URL, "http"),
			}})
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("connection did not start its handshake")
			}
			switch operation {
			case "detach":
				bridge.detach(host)
			case "close request":
				bridge.handleClose(&core.HostCall{Data: map[string]any{"version": 1}})
			case "session close":
				bridge.close()
			}
			// 正常取消应立即释放握手槽，不能等到十秒的拨号超时。
			timer := time.NewTimer(2 * time.Second)
			defer timer.Stop()
			ticker := time.NewTicker(5 * time.Millisecond)
			defer ticker.Stop()
			for len(bridge.connectSlots) != 0 {
				select {
				case <-ticker.C:
				case <-timer.C:
					t.Fatal("closing view left its handshake running")
				}
			}
			bridge.mu.Lock()
			retained := bridge.conn != nil || bridge.host != nil || bridge.dialCancel != nil
			bridge.mu.Unlock()
			if retained {
				t.Fatal("closed view retained a connection, host or dial cancellation")
			}
		})
	}
}

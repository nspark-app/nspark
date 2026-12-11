//go:build integration

package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/dynsearch"
)

// TestSessionDynamicSearchBridge 运行真实自制 TSX，验证查询、结果和选择答复。
func TestSessionDynamicSearchBridge(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, host } from "nsgo";
const out = signal("ready");
host.on("plugin.search.query", value => {
  host.call("plugin.search.results", {
    version: 1, requestId: value.requestId,
    results: [{id: "r1", title: "结果：" + value.query, subtitle: value.code}]
  }).then(reply => {
    out.set(JSON.stringify({kind:"query", code:value.code, query:value.query, accepted:reply.accepted}));
  }).catch(e => out.set("query-error:" + e.code + ":" + e.message));
});
host.on("plugin.search.select", value => {
  host.call("plugin.search.selectResult", {
    version: 1, requestId: value.requestId, enter: value.item.id === "r1"
  }).then(reply => {
    out.set(JSON.stringify({kind:"select", title:value.item.title, accepted:reply.accepted}));
  }).catch(e => out.set("select-error:" + e.code + ":" + e.message));
});
mount(() => <Text testID="dynamic-state">{out}</Text>);`)
	store, record, _ := sessionFixture(t, code, nil)
	options := sessionOptions()
	options.DynamicSearch = true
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
	app.WaitFor("text:ready", 3*time.Second)

	// nsgotest 的图线程只在交互/等待时推进，查询放到独立 goroutine，由
	// WaitUntil 驱动事件投递，避免测试线程同步阻塞导致 drain 永远不执行。
	type outcome struct {
		items []dynsearch.Item
		err   error
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	request := dynsearch.Query{
		Version: dynsearch.Version, RequestID: dynsearch.NewRequestID(),
		Code: "weather", Type: "text", Query: "北京",
	}
	queried := make(chan outcome, 1)
	go func() {
		items, queryErr := session.QueryDynamicSearch(ctx, request)
		queried <- outcome{items: items, err: queryErr}
	}()
	app.WaitUntil(3*time.Second, func() bool {
		return strings.Contains(app.Find("id:dynamic-state").Text, `"kind":"query"`)
	})
	got := <-queried
	if got.err != nil {
		t.Fatalf("QueryDynamicSearch() error = %v; plugin state = %q", got.err, app.Find("id:dynamic-state").Text)
	}
	if len(got.items) != 1 || got.items[0].ID != "r1" || got.items[0].Title != "结果：北京" || got.items[0].Subtitle != "weather" {
		t.Fatalf("QueryDynamicSearch() = %+v", got.items)
	}
	if text := app.Find("id:dynamic-state").Text; !strings.Contains(text, `"accepted":true`) {
		t.Fatalf("plugin state = %q, want accepted result", text)
	}

	selected := make(chan outcome, 1)
	go func() {
		enter, selectErr := session.SelectDynamicSearch(ctx, dynsearch.Select{
			Version: dynsearch.Version, RequestID: dynsearch.NewRequestID(),
			Code: "weather", Item: got.items[0],
		})
		items := []dynsearch.Item(nil)
		if enter {
			items = got.items
		}
		selected <- outcome{items: items, err: selectErr}
	}()
	app.WaitUntil(3*time.Second, func() bool {
		return strings.Contains(app.Find("id:dynamic-state").Text, `"kind":"select"`)
	})
	if choose := <-selected; choose.err != nil || len(choose.items) == 0 {
		t.Fatalf("SelectDynamicSearch() = %+v", choose)
	}

	// 关闭会话后不再接受新查询。
	session.Close()
	if _, err := session.QueryDynamicSearch(context.Background(), request); !errors.Is(err, ErrDynamicSearchClosed) {
		t.Fatalf("query after close error = %v", err)
	}
}

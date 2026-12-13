//go:build integration

package runtime

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	"github.com/nspark-dev/nspark/internal/titlesearch"
)

// entryPluginSource 读取只读入口 code 并输出，验证多入口打开参数可达插件。
const entryPluginSource = `import { mount, signal, Text, host } from "nsgo";
const out = signal("waiting");
mount(() => <Text testID="entry-result">{out}</Text>);
(async () => {
  const available = host.available();
  const info = available ? await host.call("plugin.entry") : null;
  out.set(JSON.stringify({ available, info }));
})();`

// TestPluginEntryCodeReachesHost 验证以具体清单入口打开时，插件能通过只读
// Host 方法取得自身 code；未指定入口时不注入 Host。
func TestPluginEntryCodeReachesHost(t *testing.T) {
	code := compileSessionSource(t, entryPluginSource)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Entries = []manifest.Entry{
			{Code: "clock", Title: "时钟", Params: map[string]string{"mode": "compact"}},
		}
	})

	options := sessionOptions()
	options.EntryCode = "clock"
	options.EntryParams = map[string]string{"mode": "compact"}
	options.EntryInput = &EntryInput{
		ImagePNG: []byte{1, 2, 3}, Files: []EntryInputFile{{Name: "scan.png", Path: "C:/scan.png"}},
		Dynamic: &DynamicSelection{RequestID: "REQ1", ItemID: "item-1", Title: "动态项"},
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
		return json.Valid([]byte(app.Find("id:entry-result").Text))
	})
	// Host 转成 JS 对象后不保证属性顺序，按协议字段核对实际载荷。
	var result struct {
		Available bool      `json:"available"`
		Info      entryInfo `json:"info"`
	}
	text := app.Find("id:entry-result").Text
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatal(err)
	}
	input := result.Info.Input
	wantDynamic := entryDynamicJSON{RequestID: "REQ1", ItemID: "item-1", Title: "动态项"}
	if !result.Available || result.Info.Code != "clock" || result.Info.Params["mode"] != "compact" ||
		input == nil || input.Image != "AQID" || len(input.Files) != 1 || input.Files[0].Name != "scan.png" ||
		input.Dynamic == nil || *input.Dynamic != wantDynamic {
		t.Fatalf("插件收到的入口参数不符：%s", text)
	}

	// 整包入口（无 code）保持空 Host。
	plainStore, plainRecord, _ := sessionFixture(t, code, nil)
	plain, err := New(t.Context(), plainStore, plainRecord.Manifest.ID, plainRecord.TransactionID, sessionOptions())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(plain.Close)
	plainApp := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		node, err := plain.Mount(cx)
		if err != nil {
			panic(err)
		}
		return node
	})
	plainApp.WaitUntil(5*time.Second, func() bool {
		return strings.Contains(plainApp.Find("id:entry-result").Text, `"available":false`)
	})
}

// TestSingletonPluginEntryUpdateReachesRunningTSX 验证更新事件及当前入口查询同步可见。
func TestSingletonPluginEntryUpdateReachesRunningTSX(t *testing.T) {
	code := compileSessionSource(t, `import { mount, signal, Text, host } from "nsgo";
const state = signal("waiting");
host.on("plugin.entry.update", async update => {
  const info = await host.call("plugin.entry");
  state.set(JSON.stringify({update, info}));
});
(async () => state.set("initial:" + JSON.stringify(await host.call("plugin.entry"))))();
mount(() => <Text testID="entry-update-state">{state}</Text>);`)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Singleton = true
		record.Manifest.Entries = []manifest.Entry{
			{Code: "clock", Title: "时钟", Params: map[string]string{"mode": "clock"}},
			{Code: "countdown", Title: "倒计时", Params: map[string]string{"mode": "compact"}},
		}
	})
	options := sessionOptions()
	options.EntryCode = "clock"
	options.EntryParams = map[string]string{"mode": "clock"}
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)

	var search *titlesearch.Search
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		search = titlesearch.New(cx)
		if err := session.BindTitleSearch(search); err != nil {
			panic(err)
		}
		node, err := session.Mount(cx)
		if err != nil {
			panic(err)
		}
		return core.View{Children: []core.Node{search.Node(cx, titlesearch.NodeOptions{}), node}}
	})
	app.WaitUntil(3*time.Second, func() bool {
		return strings.Contains(app.Find("id:entry-update-state").Text, "initial:")
	})
	if err := session.UpdateEntry("countdown", map[string]string{"mode": "compact"}, &EntryInput{
		Text: "25 分钟", ImagePNG: []byte{1, 2, 3},
	}); err != nil {
		t.Fatalf("UpdateEntry() error = %v", err)
	}
	app.WaitUntil(3*time.Second, func() bool {
		text := app.Find("id:entry-update-state").Text
		return strings.Contains(text, `"version":1`) && strings.Contains(text, `"code":"countdown"`) &&
			strings.Contains(text, `"mode":"compact"`) && strings.Contains(text, `"text":"25 分钟"`) &&
			strings.Contains(text, `"image":"AQID"`)
	})
	text := app.Find("id:entry-update-state").Text
	var result struct {
		Update entryUpdate `json:"update"`
		Info   entryInfo   `json:"info"`
	}
	if err := json.Unmarshal([]byte(text), &result); err != nil {
		t.Fatalf("解析入口更新状态 %q: %v", text, err)
	}
	if result.Update.Version != EntryUpdateVersion || result.Update.Code != "countdown" ||
		result.Update.Params["mode"] != "compact" || result.Update.Input == nil ||
		result.Update.Input.Text != "25 分钟" || result.Update.Input.Image != "AQID" ||
		result.Info.Code != "countdown" || result.Info.Params["mode"] != "compact" ||
		result.Info.Input == nil || result.Info.Input.Text != "25 分钟" || result.Info.Input.Image != "AQID" {
		t.Fatalf("事件载荷或 plugin.entry 当前值未更新：%+v", result)
	}
}

// TestNoUIEntryCompletesThroughHostPost 验证 mode=none 会话只在显式完成 Host 后发出信号。
func TestNoUIEntryCompletesThroughHostPost(t *testing.T) {
	code := compileSessionSource(t, `import { host } from "nsgo";
host.post("plugin.entry.complete");`)
	store, record, _ := sessionFixture(t, code, func(record *catalog.Record) {
		record.Manifest.Entries = []manifest.Entry{{Code: "quick", Title: "快速处理", Mode: manifest.EntryModeNone}}
	})
	options := sessionOptions()
	options.EntryCode = "quick"
	options.RunWithoutUI = true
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
	select {
	case <-session.EntryCompleted():
	case <-time.After(3 * time.Second):
		t.Fatal("mode=none entry did not signal completion")
	}
	session.Close()
	app.WaitUntil(time.Second, func() bool { return sessionDone(session) })
}

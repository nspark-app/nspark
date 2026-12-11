//go:build integration

package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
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
	store, record, _ := sessionFixture(t, code, nil)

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
		text := app.Find("id:entry-result").Text
		return strings.Contains(text, `"code":"clock"`) && strings.Contains(text, `"mode":"compact"`) &&
			strings.Contains(text, `"image":"AQID"`) && strings.Contains(text, `"name":"scan.png"`) &&
			strings.Contains(text, `"dynamic":{"requestId":"REQ1","itemId":"item-1","title":"动态项"}`) &&
			strings.Contains(text, `"available":true`)
	})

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

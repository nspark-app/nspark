package runtime

import "testing"

// TestInputJSONDynamicSelection 验证动态选择随入口输入只读暴露给插件。
func TestInputJSONDynamicSelection(t *testing.T) {
	got := inputJSON(&EntryInput{
		Dynamic: &DynamicSelection{RequestID: "REQ1", ItemID: "beijing", Title: "北京天气", Subtitle: "晴"},
	})
	if got == nil || got.Dynamic == nil {
		t.Fatalf("inputJSON() = %+v", got)
	}
	if got.Dynamic.RequestID != "REQ1" || got.Dynamic.ItemID != "beijing" ||
		got.Dynamic.Title != "北京天气" || got.Dynamic.Subtitle != "晴" {
		t.Fatalf("dynamic = %+v", got.Dynamic)
	}
	if plain := inputJSON(&EntryInput{Text: "hello"}); plain.Dynamic != nil {
		t.Fatalf("普通输入不应携带动态选择：%+v", plain.Dynamic)
	}
}

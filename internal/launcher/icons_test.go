package launcher_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"slices"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
)

func TestPluginGridCancelsOldIconsAndKeepsSelection(test *testing.T) {
	red := applicationIconFixture(test, color.RGBA{R: 255, A: 255})
	blue := applicationIconFixture(test, color.RGBA{B: 255, A: 255})
	entries := []search.Entry{
		{ID: "plugin:one", Kind: search.Plugin, Title: "Tool Alpha"},
		{ID: "plugin:two", Kind: search.Plugin, Title: "Tool Beta"},
		{ID: "app", Kind: search.Application, Title: "Tool Gamma"},
	}
	type request struct {
		ctx     context.Context
		ids     []string
		publish func(string, string)
	}
	requests := make(chan request, 8)
	app := startView(test, launcher.Options{
		Index: staticIndex(entries),
		LoadPluginIcons: func(ctx context.Context, ids []string, publish func(string, string)) {
			select {
			case requests <- request{ctx, ids, publish}:
			case <-ctx.Done():
			}
		},
	})
	nextRequest := func() request {
		test.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case current := <-requests:
				if current.ctx.Err() == nil {
					return current
				}
			case <-deadline:
				test.Fatal("未收到可见插件图标请求")
			}
		}
	}
	app.Type(queryField, "tool")
	requireOptions(test, app, "Tool Alpha", "Tool Beta", "Tool Gamma")
	first := nextRequest()
	if !slices.Equal(first.ids, []string{"plugin:one", "plugin:two"}) {
		test.Fatalf("图标请求包含无关入口 %v", first.ids)
	}
	app.Key("Right")
	first.publish("plugin:two", blue)
	first.publish("plugin:one", "file:///ignored.png")
	alpha := resultOptions + ` "Tool Alpha" >> ` + entryIcon
	beta := resultOptions + ` "Tool Beta" >> ` + entryIcon
	app.WaitUntil(time.Second, func() bool { return app.Find(beta).Image.Source.URI == blue })
	if len(app.Find(alpha).Ops) == 0 {
		test.Fatal("非 PNG 来源未保留通用插件图标")
	}
	requireSelected(test, app, "Tool Beta")
	requireQuery(test, app, "tool")
	app.Type(queryField, " a")
	requireOptions(test, app, "Tool Alpha")
	current := nextRequest()
	if first.ctx.Err() == nil || !slices.Equal(current.ids, []string{"plugin:one"}) {
		test.Fatalf("旧查询未取消或新查询包含已隐藏入口 %v", current.ids)
	}
	current.publish("plugin:one", red)
	first.publish("plugin:one", blue)
	app.Settle()
	if got := app.Find(alpha).Image.Source.URI; got != red {
		test.Fatal("旧请求覆盖当前查询图标")
	}
}

func TestViewShowsDistinctApplicationIconsAndFallback(t *testing.T) {
	red := applicationIconFixture(t, color.RGBA{R: 255, A: 255})
	blue := applicationIconFixture(t, color.RGBA{B: 255, A: 255})
	entries := []search.Entry{
		{ID: "red", Title: "App Red", IconDataURI: red},
		{ID: "blue", Title: "App Blue", IconDataURI: blue},
		{ID: "unknown", Title: "App Unknown"},
		{ID: "file", Title: "App File", IconDataURI: "file:///unused.png"},
	}
	app := startView(t, launcher.Options{Index: staticIndex(entries)})
	app.Type(queryField, "app")
	requireOptions(t, app, "App Red", "App Blue", "App Unknown", "App File")
	for _, tc := range []struct{ title, want string }{
		{"App Red", red}, {"App Blue", blue}, {"App Unknown", ""}, {"App File", ""},
	} {
		icon := app.Find(resultOptions + ` "` + tc.title + `" >> ` + entryIcon)
		if tc.want != "" {
			if icon.Kind != nsgotest.KindImage || icon.Image.Source.URI != tc.want {
				t.Errorf("%s 未使用对应的内存 PNG", tc.title)
			}
		} else if len(icon.Ops) == 0 || icon.Image.Source.URI != "" {
			t.Errorf("%s 应使用内置 SVG，不读取文件 URL", tc.title)
		}
	}
}

func TestViewNativeFallsBackWhenApplicationIconCannotDecode(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生图片解码")
	}
	entries := []search.Entry{
		{ID: "broken", Title: "Broken App", IconDataURI: "data:image/png;base64,AA=="},
	}
	app := startView(t, launcher.Options{Index: staticIndex(entries)})
	app.Type(queryField, "broken")
	selector := resultOptions + ` "Broken App" >> ` + entryIcon
	// 实际解码失败后卡片仍在，只把同一位置的位图换成内置图标。
	app.WaitUntil(time.Second, func() bool { return len(app.Find(selector).Ops) > 0 })
	requireSelected(t, app, "Broken App")
}

func applicationIconFixture(t *testing.T, pixel color.RGBA) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	draw.Draw(img, img.Bounds(), image.NewUniform(pixel), image.Point{}, draw.Src)
	var data bytes.Buffer
	if err := png.Encode(&data, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(data.Bytes())
}

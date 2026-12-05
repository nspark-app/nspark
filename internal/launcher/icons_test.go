package launcher_test

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
)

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

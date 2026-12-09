package tsxicons

import (
	"testing"
	"testing/fstest"
	"time"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"
	"github.com/nsgo-dev/nsgo/tsx"
	"github.com/nsgo-dev/nsgo/tsx/bundler"
)

// TestLucideIconsRegistered 验证完整图标集已注册，且常见名称可直接使用。
func TestLucideIconsRegistered(t *testing.T) {
	for _, name := range []string{"plus", "house", "settings", "triangle-alert", "panel-left"} {
		if lucideIcons[name] == nil {
			t.Fatalf("Lucide icon %q is not registered", name)
		}
	}
	if len(lucideIcons) < 2000 {
		t.Fatalf("registered Lucide icons = %d, want the full set", len(lucideIcons))
	}
}

// TestLucideIconsRender 验证插件可通过名称使用宿主注册的 Lucide 图标。
func TestLucideIconsRender(t *testing.T) {
	bundle, err := bundler.Compile(fstest.MapFS{"main.tsx": {Data: []byte(`import { mount, View } from "nsgo";
import { Button } from "nsgo/ui";
mount(() => <View>
  <Button testID="icon-plus" text="plus" icon="plus" />
  <Button testID="icon-house" text="house" icon="house" />
  <Button testID="icon-settings" text="settings" icon="settings" />
</View>);`)}}, "main.tsx")
	if err != nil {
		t.Fatal(err)
	}

	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return tsx.App("main.tsx", bundle)(cx)
	})
	for _, testID := range []string{"icon-plus", "icon-house", "icon-settings"} {
		button := app.WaitFor("id:"+testID, time.Second)
		app.Settle()
		if !hasDrawing(button) {
			t.Fatalf("%s did not render a drawing", testID)
		}
	}
}

// hasDrawing 检查控件子树中是否存在已绘制内容的图标画布。
func hasDrawing(view *nsgotest.View) bool {
	if view.Kind == nsgotest.KindCanvas && len(view.Ops) > 0 {
		return true
	}
	for _, child := range view.Children {
		if hasDrawing(child) {
			return true
		}
	}

	return false
}

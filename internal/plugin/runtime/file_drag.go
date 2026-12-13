package runtime

import (
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/tsx"
)

type pluginFileDrag struct {
	Paths     func() []string
	Children  []core.Node
	Class     string
	StyleFunc func() core.Style
}

func (component pluginFileDrag) Render(cx *core.Scope) core.Node {
	paths := func() []string {
		if cx.CheckAccess(core.AccessRequest{Permission: core.AccessHost, Resource: "filesystem.read"}) != nil || component.Paths == nil {
			return nil
		}
		return component.Paths()
	}
	return core.View{Class: component.Class, StyleFunc: component.StyleFunc, Children: component.Children,
		Desktop: core.DesktopViewProps{DragFiles: paths}}
}

func init() {
	tsx.Register("nspark/native", map[string]core.Node{"FileDrag": pluginFileDrag{}}, tsx.SandboxSafe())
}

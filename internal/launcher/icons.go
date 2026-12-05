package launcher

import (
	"embed"
	"io/fs"
	"path"
	"strings"
	"sync"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/search"
)

// 只嵌入选用的 nsgo-iconify 素材；许可随 NSGo 构建汇总到第三方声明。
//
//go:embed icons/*.svg icons/LICENSE icons/NOTICE
var iconFiles embed.FS

var entryIcons = sync.OnceValue(func() map[string]*core.SVG {
	files, err := fs.Glob(iconFiles, "icons/*.svg")
	if err != nil {
		panic(err)
	}
	icons := make(map[string]*core.SVG, len(files))
	for _, file := range files {
		data, err := iconFiles.ReadFile(file)
		if err != nil {
			panic(err)
		}
		icons[strings.TrimSuffix(path.Base(file), ".svg")] = core.MustParseSVG(data)
	}
	return icons
})

// entryIcon 优先显示 Windows 适配器已经读出的位图；加载失败时仍保留内置图标。
func entryIcon(entry search.Entry) core.Node {
	fallback := bundledIcon(entry)
	// 这里只接受内存中的 PNG，不把搜索目标或其他 URL 交给 NSGo 加载。
	if !strings.HasPrefix(entry.IconDataURI, "data:image/png;base64,") {
		return fallback
	}

	return core.Dynamic(func(cx *core.Scope) core.Node {
		failed := core.NewSignal(cx, false)
		return core.Dynamic(func(*core.Scope) core.Node {
			if failed.Get() {
				return fallback
			}
			return core.Image{
				TestID:  "launcher-icon",
				Class:   "size-8 shrink-0",
				Source:  core.Src(entry.IconDataURI),
				OnError: func(error) { failed.Set(true) },
			}
		})
	})
}

// bundledIcon 返回随应用打包的分类图标，没有指定素材时使用通用图标。
func bundledIcon(entry search.Entry) core.SVGView {
	icons := entryIcons()
	icon := icons[entry.Icon]
	if icon == nil {
		if entry.Kind == search.Setting || entry.Kind == search.HostSetting {
			icon = icons["settings"]
		} else {
			icon = icons["apps"]
		}
	}
	return core.SVGView{
		TestID: "launcher-icon",
		Class:  "size-8 shrink-0",
		SVG:    icon,
	}
}

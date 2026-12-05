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

// entryIcon 只从随应用打包的图标中选择，不读取快捷方式目标或访问网络。
func entryIcon(entry search.Entry) core.Node {
	icons := entryIcons()
	icon := icons[entry.Icon]
	if icon == nil {
		if entry.Kind == search.Setting {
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

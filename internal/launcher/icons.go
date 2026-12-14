package launcher

import (
	"context"
	"embed"
	"io/fs"
	"path"
	"strings"
	"sync"
	"time"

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

// pluginIcons 只给当前网格提交一次批量读取。查询变化、切换正文和隐藏均取消旧任务。
func (s *state) pluginIcons(cx *core.Scope, visible []search.Entry) map[string]*core.Signal[string] {
	load := s.opts.LoadPluginIcons
	if load == nil {
		return nil
	}
	var ids []string
	for _, entry := range visible {
		if entry.Kind == search.Plugin {
			ids = append(ids, entry.ID)
		}
	}
	if len(ids) == 0 || (s.opts.WindowVisible != nil && !s.opts.WindowVisible()) {
		return nil
	}
	ctx, cancel := context.WithTimeout(cx.Context(), 5*time.Second)
	cx.Cleanup(cancel)
	icons := make(map[string]*core.Signal[string], len(ids))
	for _, id := range ids {
		icons[id] = core.NewSignal(cx, "")
	}
	go load(ctx, ids, func(id, uri string) {
		icon := icons[id]
		if ctx.Err() != nil || icon == nil {
			return
		}
		cx.Post(func() {
			if ctx.Err() == nil {
				icon.Set(uri)
			}
		})
	})
	return icons
}

// 插件图标只在独立节点订阅，迟到位图不会重建网格或重置选择。
func entryIcon(entry search.Entry, plugin *core.Signal[string]) core.Node {
	fallback := bundledIcon(entry)
	if plugin != nil {
		return core.Dynamic(func(*core.Scope) core.Node {
			return entryImage(plugin.Get(), fallback)
		})
	}
	return entryImage(entry.IconDataURI, fallback)
}

func entryImage(uri string, fallback core.SVGView) core.Node {
	// 这里只接受内存中的 PNG，不把搜索目标或其他 URL 交给 NSGo 加载。
	if !strings.HasPrefix(uri, "data:image/png;base64,") {
		return fallback
	}

	return core.Dynamic(func(cx *core.Scope) core.Node {
		failed := core.NewSignal(cx, false)
		return core.Dynamic(func(*core.Scope) core.Node {
			if failed.Get() {
				return fallback
			}
			return core.Image{
				TestID:     fallback.TestID,
				Class:      fallback.Class,
				Style:      fallback.Style,
				Source:     core.Src(uri),
				ResizeMode: core.Contain,
				OnError:    func(error) { failed.Set(true) },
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

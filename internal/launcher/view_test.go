package launcher_test

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/nsgo-dev/nsgo" // 链接 NSGo 的原生测试宿主。
	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/launcher"
	"github.com/nspark-dev/nspark/internal/search"
)

const (
	surfaceRoot   = "id:launcher-surface"
	panelRoot     = "id:launcher-panel"
	queryField    = "id:launcher-query"
	resultList    = "id:launcher-results"
	resultOptions = resultList + " >> role:option"
	resultGrid    = resultList + " >> id:launcher-grid"
	sectionTitle  = "id:launcher-section-title"
	expandButton  = "id:launcher-expand"
	entryIcon     = "id:launcher-icon"
	brandMark     = "id:launcher-brand"
	emptyState    = "id:launcher-empty"
	openError     = "id:launcher-error"

	columnsAt800 = 9
	collapsed    = 2 * columnsAt800

	lightSelectedRGB = 0xE4E4E4
	lightHoverRGB    = 0xEEEEEE
	layoutTolerance  = 1 // 允许显示缩放产生的亚像素取整。
)

// TestMain 将原生目标的测试交给 NSGo 测试宿主；普通 go test 仍使用无头模式。
func TestMain(m *testing.M) { nsgotest.Main(m) }

func TestViewHighlightsLiteralSearchMatch(t *testing.T) {
	app := startView(t, launcher.Options{Index: staticIndex([]search.Entry{{ID: "display", Title: "显示设置"}})})
	app.Type(queryField, "设置")
	app.WaitFor(resultOptions, time.Second)
	span := app.Span(resultOptions + " >> text:设置")
	if span.Start != len("显示") || span.End != len("显示设置") || span.Background.Color != core.RGB(lightSelectedRGB) {
		t.Fatalf("literal match span = %+v", span)
	}
	if strings.Join(app.Texts(), "") == "" {
		t.Fatal("highlight spans lost visible title content")
	}
}

// TestViewShowsDynamicResults 验证动态条目追加在静态匹配之后并显示副标题，
// 同时把已提交查询交给宿主驱动动态搜索。
func TestViewShowsDynamicResults(t *testing.T) {
	var queries []string
	results := []search.Entry{
		{
			ID: "plugin:dev.example.weather#weather@REQ:beijing", Title: "北京天气", Subtitle: "晴 25°C",
			Kind: search.Plugin, Dynamic: &search.DynamicResult{
				PluginID: "dev.example.weather", EntryCode: "weather", RequestID: "REQ", ItemID: "beijing",
			},
		},
	}
	app := startView(t, launcher.Options{
		Index:          staticIndex([]search.Entry{{ID: "static", Title: "Static Tool"}}),
		OnQuery:        func(text string) { queries = append(queries, text) },
		DynamicEntries: func() []search.Entry { return results },
	})
	app.Type(queryField, "tool")
	requireOptions(t, app, "Static Tool", "北京天气")
	if got := app.Find("id:launcher-subtitle").Text; got != "晴 25°C" {
		t.Fatalf("副标题 = %q", got)
	}
	if len(queries) == 0 || queries[len(queries)-1] != "tool" {
		t.Fatalf("OnQuery 回调 = %v", queries)
	}

	// 清空查询后宿主也应收到复位通知，旧动态结果不能继续保留。
	app.Key("Escape")
	app.WaitUntil(time.Second, func() bool { return app.Find(queryField).Text == "" })
	if last := queries[len(queries)-1]; last != "" {
		t.Fatalf("清空后 OnQuery 回调 = %q", last)
	}
}

// TestViewAppendsQueryMatchedEntries 验证 over/regex 内容入口按查询文本追加，
// 打开时携带查询文本，且不进入最近使用列表。
func TestViewAppendsQueryMatchedEntries(t *testing.T) {
	const query = "https://example.com"
	opened := make(chan search.Entry, 1)
	app := startView(t, launcher.Options{
		Index: staticIndex([]search.Entry{{ID: "static", Title: "Static Tool"}}),
		QueryEntries: func(text string) []search.Entry {
			if text != query {
				return nil
			}
			return []search.Entry{{
				ID: "plugin:dev.example.url#url", Title: "打开网址", Kind: search.Plugin,
				Input: &search.Input{Text: text},
			}}
		},
		Open: func(entry search.Entry) error {
			opened <- entry
			return nil
		},
	})
	app.Type(queryField, query)
	requireOptions(t, app, "打开网址")
	app.Key("Enter")
	select {
	case entry := <-opened:
		if entry.Input == nil || entry.Input.Text != query {
			t.Fatalf("打开请求丢失查询文本：%+v", entry.Input)
		}
	case <-time.After(time.Second):
		t.Fatal("内容匹配入口没有打开")
	}

	// 内容入口依赖打开时的文本，不能作为跨查询复用的最近使用项。
	app.Key("Escape")
	app.WaitUntil(time.Second, func() bool { return app.Find(queryField).Text == "" })
	if app.Exists(`role:option "打开网址"`) {
		t.Fatal("内容匹配入口进入了最近使用列表")
	}
}

func TestViewFiltersAndResetsSelection(t *testing.T) {
	app := startView(t, launcher.Options{Index: staticIndex(toolEntries())})
	requireCompactView(t, app)
	if app.Exists(brandMark) {
		t.Fatal("未传入品牌标识时不应显示品牌图标")
	}
	if !app.Find(queryField).Focused {
		t.Fatal("the search field should take focus on mount")
	}

	app.Type(queryField, "tool")
	requireOptions(t, app, "Tool Alpha", "Tool Atlas", "Tool Beta")
	requireSelected(t, app, "Tool Alpha")

	// 左右方向键像 ZTools 一样逐项循环，焦点和查询文本都留在搜索框。
	app.Key("Left")
	requireSelected(t, app, "Tool Beta")
	requireQuery(t, app, "tool")
	app.Key("Right")
	requireSelected(t, app, "Tool Alpha")
	app.Key("Right")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Left")
	requireSelected(t, app, "Tool Alpha")

	app.Key("Tab")
	requireSelected(t, app, "Tool Atlas")

	// 原选中项仍匹配细化后的查询，验证回到首项并非因为旧选中项消失。
	app.Type(queryField, " a")
	requireOptions(t, app, "Tool Alpha", "Tool Atlas")
	requireSelected(t, app, "Tool Alpha")
}

func TestViewKeyboardNavigationWraps(t *testing.T) {
	app := startView(t, launcher.Options{Index: staticIndex(toolEntries())})
	app.Type(queryField, "tool")
	requireSelected(t, app, "Tool Alpha")

	app.Key("Shift+Tab")
	requireSelected(t, app, "Tool Beta")
	app.Key("Tab")
	requireSelected(t, app, "Tool Alpha")
	app.Key("Tab")
	requireSelected(t, app, "Tool Atlas")

	// 同一行即使有多个入口，上下键也不能把选中项横向移走。
	app.Key("Up")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Down")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Shift+Tab")
	requireSelected(t, app, "Tool Alpha")
	requireQuery(t, app, "tool")
}

func TestViewNativeHoverKeepsKeyboardHighlight(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("此用例依赖 Windows 原生鼠标事件")
	}
	app := startView(t, launcher.Options{Index: staticIndex(toolEntries())})
	app.Type(queryField, "tool")
	const beta = resultOptions + " Tool Beta"
	app.WaitFor(beta, time.Second)
	requireCardInViewport(t, app.Find(beta), app.Find(resultList))
	app.Hover(beta)
	requireSelected(t, app, "Tool Alpha")
	requireCardBackground(t, app.Find(beta), core.RGB(lightHoverRGB))

	app.Key("Tab")
	requireSelected(t, app, "Tool Atlas")
	requireCardBackground(t, app.Find(beta), core.RGB(lightHoverRGB))
	requireCardBackground(t, app.Find(resultOptions+" Tool Atlas"), core.RGB(lightSelectedRGB))

	// 按 ZTools 卡片的样式顺序，鼠标不动时选中背景也优先于悬停背景。
	app.Key("Tab")
	requireSelected(t, app, "Tool Beta")
	requireCardBackground(t, app.Find(beta), core.RGB(lightSelectedRGB))
}

func TestViewGridVerticalNavigation(t *testing.T) {
	entries := gridEntries(20)
	app := startView(t, launcher.Options{Index: staticIndex(entries)})
	app.Type(queryField, "grid")

	// 左右方向键在可见项列表内首尾循环，折叠时可见范围只有前 18 项。
	requireSelected(t, app, "Grid 01")
	app.Key("Left")
	requireSelected(t, app, "Grid 18")
	app.Key("Right")
	requireSelected(t, app, "Grid 01")
	app.Key("Right")
	requireSelected(t, app, "Grid 02")
	app.Key("Left")
	requireSelected(t, app, "Grid 01")

	app.Key("Tab")
	requireSelected(t, app, "Grid 02")
	app.Key("Down")
	requireSelected(t, app, "Grid 11")
	app.Key("Down") // 折叠时第二行向下循环到第一行同列。
	requireSelected(t, app, "Grid 02")
	app.Key("Up")
	requireSelected(t, app, "Grid 11")
	app.Key("Up")
	requireSelected(t, app, "Grid 02")

	app.Press(expandButton)
	app.Key("Tab")
	requireSelected(t, app, "Grid 03")
	app.Key("Down")
	requireSelected(t, app, "Grid 12")
	app.Key("Down") // 第三行只有两项，第三列落到第二列。
	requireSelected(t, app, "Grid 20")
	app.Key("Right") // 末项继续向右循环到首项。
	requireSelected(t, app, "Grid 01")
	app.Key("Left")
	requireSelected(t, app, "Grid 20")
	app.Key("Down")
	requireSelected(t, app, "Grid 02")
	app.Key("Tab")
	app.Key("Up") // 第一行向上循环时同样按短行的有效列落位。
	requireSelected(t, app, "Grid 20")
	app.Key("Up")
	requireSelected(t, app, "Grid 11")
	requireQuery(t, app, "grid")
}

func TestViewSearchGridExpandsAndCollapses(t *testing.T) {
	entries := gridEntries(20)
	titles := entryTitles(entries)
	var opened []string
	app := startView(t, launcher.Options{
		Index: staticIndex(entries),
		Open: func(entry search.Entry) error {
			opened = append(opened, entry.ID)
			return nil
		},
	})
	app.Type(queryField, "grid")
	requireSection(t, app, "最佳搜索结果")
	requireGrid(t, app, columnsAt800, titles[:collapsed]...)
	requireSelected(t, app, "Grid 01")

	// 同一种来源的两个显式图标和默认图标应分别绘制，而不是共用占位图。
	first := app.Find(resultOptions + " Grid 01 >> " + entryIcon)
	second := app.Find(resultOptions + " Grid 02 >> " + entryIcon)
	fallback := app.Find(resultOptions + " Grid 03 >> " + entryIcon)
	if reflect.DeepEqual(first.Ops, second.Ops) || reflect.DeepEqual(first.Ops, fallback.Ops) ||
		reflect.DeepEqual(second.Ops, fallback.Ops) {
		t.Fatal("不同图标的入口不应绘制相同的图案")
	}

	app.Find(expandButton + ` >> text:"展开 (20)"`)
	app.Press(expandButton)
	app.Find(expandButton + ` >> text:"收起"`)
	requireGrid(t, app, columnsAt800, titles...)
	requireQuery(t, app, "grid")
	app.Key("Tab")
	app.Key("Tab")
	requireSelected(t, app, "Grid 03")
	app.Key("Up") // 展开的第三行只有两项，第三列先夹到第二列。
	requireSelected(t, app, "Grid 20")
	app.Key("Enter")

	// 按 ZTools 的规则，第三行第二列收起后落在最后可见行的第二列。
	app.Press(expandButton)
	app.Find(expandButton + ` >> text:"展开 (20)"`)
	requireGrid(t, app, columnsAt800, titles[:collapsed]...)
	requireSelected(t, app, "Grid 11")
	requireQuery(t, app, "grid")
	app.Key("Enter")

	// 再次展开不能恢复已被收起操作替换的选中项。
	app.Press(expandButton)
	requireSelected(t, app, "Grid 11")
	app.Press(expandButton)
	app.Key("Up")
	app.Key("Shift+Tab")
	requireSelected(t, app, "Grid 01")
	app.Key("Shift+Tab")
	requireSelected(t, app, "Grid 18")
	app.Key("Enter")
	if want := []string{"grid-20", "grid-11", "grid-18"}; !slices.Equal(opened, want) {
		t.Fatalf("展开和收起后的 Enter 打开 %q，期望 %q", opened, want)
	}
	app.Key("Tab")
	requireSelected(t, app, "Grid 01")
	app.Key("Down")
	requireSelected(t, app, "Grid 10")
	app.Key("Shift+Tab")
	requireSelected(t, app, "Grid 09")
	app.Key("Tab")
	requireSelected(t, app, "Grid 10")

	// 恰好两行时，即使最后一行排满，也没有展开入口。
	app.Type(queryField, " filtered")
	requireGrid(t, app, columnsAt800, titles[:collapsed]...)
	if app.Exists(expandButton) {
		t.Fatal("恰好两行结果时不应出现展开按钮")
	}
}

func TestViewGridFits720PointWorkArea(t *testing.T) {
	// 工作区扣除两侧阴影留白后才得到视觉内容宽度，再据此计算列数。
	const width, columns = 720, 7
	visualWidth := width - 2*launcher.PanelShadowInset
	entries := gridEntries(20)
	// 显示器全幅与可用工作区不同，测试窗口按工作区宽度设置。
	app, surface := startTransparentView(t, launcher.Options{Index: staticIndex(entries)},
		nsgotest.Size(width, 600),
		nsgotest.Environment(core.Environment{
			OS: core.OSWindows, Idiom: core.IdiomDesktop, DisplayID: "test-display",
			Displays: []core.DisplayInfo{{
				ID: "test-display", Main: true, Scale: 1,
				Frame:        core.Bounds{Size: core.Size{Width: 800, Height: 600}},
				VisibleFrame: core.Bounds{Size: core.Size{Width: width, Height: 560}},
			}},
		}),
	)
	surface.Type(queryField, "grid")
	settleSearchFrame(app)
	want := entryTitles(entries)[:2*columns]
	surface.WaitUntil(time.Second, func() bool {
		rows := surface.Query(resultOptions)
		if len(rows) != len(want) {
			return false
		}
		for i, row := range rows {
			if row.Props.Label != want[i] {
				return false
			}
		}
		return true
	})
	// 使用窗口自身的模型检查行列，不能把手动创建的窗口当作 App 主表面。
	requireGridLayout(t, surface, columns, want...)
	surface.Find(expandButton + ` >> text:"展开 (20)"`)
	viewport := surface.Find(resultList)
	gridWidth, viewportWidth := surface.Find(resultGrid).Bounds().Size.Width, viewport.Bounds().Size.Width
	if math.Abs(float64(gridWidth-visualWidth)) > layoutTolerance || math.Abs(float64(viewportWidth-visualWidth)) > layoutTolerance {
		t.Fatalf("网格和视口宽度 = %v、%v pt，期望均为 %v pt", gridWidth, viewportWidth, visualWidth)
	}
	// 视觉内容加两侧留白正好占满工作区。
	if got := surface.Find(surfaceRoot).Bounds().Size.Width; math.Abs(float64(got-width)) > layoutTolerance {
		t.Fatalf("含阴影留白的窗口宽度 = %v pt，期望 %v pt", got, width)
	}
	for _, card := range surface.Query(resultOptions) {
		requireCardInViewport(t, card, viewport)
	}
}

func TestViewRecentGridResetsExpansionWhenReturningToSearch(t *testing.T) {
	entries := gridEntries(20)
	titles := entryTitles(entries)
	var opened []string
	app := startView(t, launcher.Options{
		Index: staticIndex(entries),
		Open: func(entry search.Entry) error {
			opened = append(opened, entry.ID)
			return nil
		},
	})
	requireCompactView(t, app)
	app.Type(queryField, "grid")
	settleSearchFrame(app)
	app.Press(expandButton)
	app.Find(expandButton + ` >> text:"收起"`)

	// 通过真实点击生成最近使用记录；伪回调只截获打开目标，不启动外部应用。
	wantOpened := make([]string, 0, len(entries))
	for _, entry := range entries {
		app.Press(resultOptions + " " + entry.Title)
		wantOpened = append(wantOpened, entry.ID)
	}
	if !slices.Equal(opened, wantOpened) {
		t.Fatalf("点击网格打开 %q，期望 %q", opened, wantOpened)
	}

	app.Clear(queryField)
	settleSearchFrame(app)
	app.WaitUntil(time.Second, func() bool { return app.Find(sectionTitle).Text == "最近使用" })
	requireQuery(t, app, "")
	requireSection(t, app, "最近使用")
	recentTitles := slices.Clone(titles)
	slices.Reverse(recentTitles)
	requireGrid(t, app, columnsAt800, recentTitles[:collapsed]...)
	requireSelected(t, app, "Grid 20")
	app.Find(expandButton + ` >> text:"展开 (20)"`)
	app.Press(expandButton)
	app.Find(expandButton + ` >> text:"收起"`)
	requireGrid(t, app, columnsAt800, recentTitles...)

	app.Type(queryField, "grid")
	requireSection(t, app, "最佳搜索结果")
	requireGrid(t, app, columnsAt800, titles[:collapsed]...)
	requireSelected(t, app, "Grid 01")
	app.Find(expandButton + ` >> text:"展开 (20)"`)
}

func TestViewShowsOptionalBrandBesideSearchField(t *testing.T) {
	brand := core.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><rect width="16" height="16" fill="#2764e7"/></svg>`))
	app := startView(t, launcher.Options{Brand: brand})
	requireCompactView(t, app)
	requireQuery(t, app, "")
	field := app.Find(queryField).Bounds()
	mark := app.Find(brandMark)
	bounds := mark.Bounds()
	if len(mark.Ops) == 0 || bounds.Origin.X < field.Origin.X+field.Size.Width-1 ||
		bounds.Origin.Y >= field.Origin.Y+field.Size.Height || bounds.Origin.Y+bounds.Size.Height <= field.Origin.Y {
		t.Fatalf("品牌标识应画在搜索框右侧同一行：标识 %v，搜索框 %v", bounds, field)
	}
}

// TestViewHeaderLeavesNativeDragSpace 验证输入不再占满整条搜索栏，按钮仍保持独立点击。
// 此用例只约束公开拖动属性和布局；系统窗口移动另需真实鼠标验证。
func TestViewHeaderLeavesNativeDragSpace(t *testing.T) {
	brand := core.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><rect width="16" height="16"/></svg>`))
	opened := 0
	app := startView(t, launcher.Options{Brand: brand, OpenSettings: func() { opened++ }})
	header := app.Find("id:launcher-header")
	if header.Props.WindowDrag != core.WindowDragOn {
		t.Fatal("搜索栏空白区域应使用原生窗口拖动")
	}
	field := app.Find(queryField).Bounds()
	if available := header.Bounds().Size.Width - field.Size.Width; available < 100 {
		t.Fatalf("空搜索框挤占拖动区域：输入 %v，标题栏 %v", field, header.Bounds())
	}
	if app.Find("id:launcher-query-region").Props.WindowDrag != core.WindowDragOff ||
		app.Find(brandMark).Props.WindowDrag != core.WindowDragOff {
		t.Fatal("输入和设置按钮不应继承拖动")
	}
	app.Press(brandMark)
	if opened != 1 {
		t.Fatalf("品牌按钮点击次数 = %d，期望 1", opened)
	}
	app.Type(queryField, "tool")
	requireQuery(t, app, "tool")
}

// TestViewCompositionWidthAndCommittedSearch 验证已发布组合事件的布局与提交后的搜索合同。
// 不替代微软输入法的 TSF/IMM32 实测，也不证明后端未漏报事件。
func TestViewCompositionWidthAndCommittedSearch(t *testing.T) {
	index := search.NewIndex([]search.Entry{
		{ID: "datetime", Title: "日期和时间", Kind: search.Setting},
		{ID: "composition-canary", Title: "shijianshijianshijian", Kind: search.Setting},
	})
	var reads atomic.Int64
	app := startView(t, launcher.Options{Index: func() *search.Index { reads.Add(1); return index }})
	app.Compose(queryField, "shijianshijianshijian")
	settleSearchFrame(app)
	if app.Find("id:launcher-query-region").Bounds().Size.Width <= 150 {
		t.Fatal("组合文本未扩展输入宽度")
	}
	// 原生编辑值可以包含拼音；不能把它等同于已提交查询。用索引读取和匹配哨兵约束真实搜索。
	if field := app.Find(queryField); field.Input.Placeholder != "" || reads.Load() != 0 || app.Exists(resultOptions) {
		t.Fatalf("组合阶段编辑 = %q，placeholder = %q，索引读取 = %d，结果 = %v", field.Text, field.Input.Placeholder, reads.Load(), app.Query(resultOptions))
	}
	app.Compose(queryField, "")
	requireQuery(t, app, "")
	app.Compose(queryField, "shijian")
	app.Commit(queryField, "时间")
	requireQuery(t, app, "时间")
	requireOptions(t, app, "日期和时间")
	// 后续空格不应是搜索生效的前置条件；TrimSpace 后仍保持同一结果。
	app.Type(queryField, " ")
	requireOptions(t, app, "日期和时间")
}

// TestViewCompositionEventOrders 用公开平台报告覆盖两种到达顺序，不借原生显示文本推断搜索词。
// 帧之前不得查询临时拼音，提交、取消和空组合通知均不得吞掉原有查询。
func TestViewCompositionEventOrders(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例显式模拟平台事件与显示帧")
	}
	for _, tc := range []struct {
		name        string
		textFirst   bool
		finishFirst bool
		cancel      bool
	}{
		{name: "文本先到_提交", textFirst: true},
		{name: "组合先到_提交"},
		{name: "文本先到_取消", textFirst: true, cancel: true},
		{name: "组合先到_取消", cancel: true},
		{name: "结束先到_提交", textFirst: true, finishFirst: true},
		{name: "结束先到_取消", finishFirst: true, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			index := search.NewIndex([]search.Entry{
				{ID: "time", Title: "日期和时间", Kind: search.Setting},
				{ID: "settings", Title: "设置", Kind: search.Setting},
				{ID: "canary", Title: "shezhi", Kind: search.Setting},
			})
			var reads atomic.Int64
			app := startView(t, launcher.Options{Index: func() *search.Index { reads.Add(1); return index }})
			app.Type(queryField, "时间")
			requireOptions(t, app, "日期和时间")
			before := reads.Load()
			id := app.Find(queryField).ID
			reportText := func(text string, count uint32) {
				app.Report(nsgotest.Event{Kind: nsgotest.EventChangeText, ID: id, Text: text, Count: count})
			}
			reportComposition := func(value core.Composition) {
				app.Report(nsgotest.Event{Kind: nsgotest.EventCompositionChange, ID: id, Text: value.Text, Finished: !value.Composing})
			}
			if tc.textFirst {
				reportText("shezhi", 10)
				// 即使先 settle 图线程，显示帧前也不能把临时编辑送进索引。
				if reads.Load() != before {
					t.Fatal("组合通知到达前已搜索临时编辑")
				}
			}
			reportComposition(core.Composition{Composing: true})
			if !tc.textFirst {
				reportText("shezhi", 10)
			}
			reportComposition(core.Composition{Composing: true, Text: "shezhi"})
			requireOptions(t, app, "日期和时间")
			if reads.Load() != before || app.Find(queryField).Input.Placeholder != "" {
				t.Fatal("组合期间不应搜索或保留提示词")
			}
			final, want := "设置", "设置"
			if tc.cancel {
				final, want = "时间", "日期和时间"
			}
			if tc.finishFirst {
				reportComposition(core.Composition{})
				reportText(final, 11)
			} else {
				reportText(final, 11)
				reportComposition(core.Composition{})
			}
			requireOptions(t, app, want)
			if tc.cancel && reads.Load() != before {
				t.Fatal("取消组合不应重新搜索未变化的已提交查询")
			}
		})
	}
}

// TestViewCompositionWidthUsesFullEdit 不把已发布查询拼接到完整原生编辑值上。
// 显式报告 Windows 的完整编辑文本，覆盖未发布字符、中间插入和选区替换。
func TestViewCompositionWidthUsesFullEdit(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例显式模拟完整编辑与组合片段报告")
	}
	for _, tc := range []struct {
		name        string
		query       string
		editing     string
		composition string
	}{
		{name: "未发布字符", query: "a", editing: "abshijianshijian", composition: "shijianshijian"},
		{name: "中间插入", query: "prefixsuffix", editing: "prefixshijiansuffix", composition: "shijian"},
		{name: "选区替换", query: "longselectedtext", editing: "shijian", composition: "shijian"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := startView(t, launcher.Options{})
			app.Type(queryField, tc.query)
			settleSearchFrame(app)
			id := app.Find(queryField).ID
			app.Report(nsgotest.Event{Kind: nsgotest.EventChangeText, ID: id, Text: tc.editing, Count: 10})
			want := app.Find("id:launcher-query-region").Bounds().Size.Width
			app.Report(nsgotest.Event{Kind: nsgotest.EventCompositionChange, ID: id, Text: tc.composition})
			if got := app.Find("id:launcher-query-region").Bounds().Size.Width; math.Abs(float64(got-want)) > layoutTolerance {
				t.Fatalf("组合宽度 = %v，完整编辑 %q 的宽度 = %v", got, tc.editing, want)
			}
		})
	}
}

// TestViewCompositionCancelKeepsQuery 通过实际 Compose/取消路径保留组合前的已提交查询。
func TestViewCompositionCancelKeepsQuery(t *testing.T) {
	app := startView(t, launcher.Options{Index: staticIndex([]search.Entry{
		{ID: "time", Title: "日期和时间", Kind: search.Setting},
		{ID: "canary", Title: "shijianshijian", Kind: search.Setting},
	})})
	app.Type(queryField, "时间")
	requireOptions(t, app, "日期和时间")
	app.Compose(queryField, "shijianshijian")
	requireOptions(t, app, "日期和时间")
	app.Compose(queryField, "")
	settleSearchFrame(app)
	requireQuery(t, app, "时间")
	requireOptions(t, app, "日期和时间")
}

// TestViewSubmitBeforeSearchFrame 不等待显示帧就提交，也只能打开最新查询的目标。
func TestViewSubmitBeforeSearchFrame(t *testing.T) {
	var opened []string
	app := startView(t, launcher.Options{
		Index: staticIndex(toolEntries()),
		Open: func(entry search.Entry) error {
			opened = append(opened, entry.ID)
			return nil
		},
	})
	app.Type(queryField, "alpha")
	requireOptions(t, app, "Tool Alpha")
	app.Clear(queryField)
	app.Type(queryField, "beta")
	app.Key("Enter")
	if !slices.Equal(opened, []string{"beta"}) {
		t.Fatalf("新编辑提交打开 = %q，期望只打开 beta", opened)
	}
}

// TestViewWindowMoveKeepsSearchInput 用合成报告约束输入保留及局部尺寸响应，不替代多屏/DPI 实测。
func TestViewWindowMoveKeepsSearchInput(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例模拟窗口及工作区环境报告")
	}
	for _, tc := range []struct {
		name      string
		client    core.Size
		area      core.Size
		wantWidth core.Points
	}{
		{name: "同屏移动", client: core.Size{Width: 704, Height: 411},
			area: core.Size{Width: 720, Height: 420}, wantWidth: 704},
		{name: "客户区变化", client: core.Size{Width: 624, Height: 400},
			area: core.Size{Width: 720, Height: 420}, wantWidth: 624},
		{name: "工作区收窄", client: core.Size{Width: 704, Height: 411},
			area: core.Size{Width: 600, Height: 380}, wantWidth: 584},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := core.Environment{
				OS: core.OSWindows, Idiom: core.IdiomDesktop,
				WindowFrame: core.WindowFrame{X: 20, Y: 40, Move: true, Width: 720, Height: 420},
				Displays: []core.DisplayInfo{{ID: "fixture", Main: true, Scale: 1,
					VisibleFrame: core.Bounds{Size: core.Size{Width: 720, Height: 420}},
				}},
				DisplayID: "fixture",
			}
			brand := core.MustParseSVG([]byte(`<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10" fill="currentColor"/></svg>`))
			app := startView(t, launcher.Options{Brand: brand},
				nsgotest.Size(704, 411), nsgotest.Environment(env))
			// 长文本触发输入最大宽度，工作区变窄时只改输入局部样式。
			text := strings.Repeat("tool", 48)
			app.Type(queryField, text)
			app.Select(queryField, 1, 3)
			before := app.Find(queryField)
			inputID, selection := before.ID, before.Selection

			if tc.name != "工作区收窄" {
				// 位置只改变 X，客户区与显示器报告保持不变。
				env.WindowFrame.X += 64
				app.SetEnvironment(env)
			} else {
				env.Displays[0].VisibleFrame.Size = tc.area
				app.SetEnvironment(env)
			}
			if tc.name == "客户区变化" {
				app.Resize(tc.client.Width, tc.client.Height)
			}
			after := app.Find(queryField)
			if after.ID != inputID || after.Text != text || after.Selection != selection || !after.Focused {
				t.Fatalf("窗口报告变化重建或改写了输入：id=%d（期望 %d），文本=%q，选区=%+v（期望 %+v），焦点=%v",
					after.ID, inputID, after.Text, after.Selection, selection, after.Focused)
			}
			card := app.Find(panelRoot).Bounds()
			region := app.Find("id:launcher-query-region").Bounds()
			brandBounds := app.Find(brandMark).Bounds()
			// 卡片比窗口外框小透明阴影留白；这里只断言客户区报告驱动的实际布局宽度。
			if card.Size.Width != tc.wantWidth || region.Size.Width != tc.wantWidth-58 ||
				brandBounds.Origin.X+brandBounds.Size.Width > card.Origin.X+card.Size.Width+layoutTolerance {
				t.Fatalf("局部宽度或品牌留白未更新：card=%+v region=%+v brand=%+v，期望卡片宽度=%v",
					card, region, brandBounds, tc.wantWidth)
			}
		})
	}
}

// TestNativeViewGeometryKeepsSearchEditing 验证公开窗口 API 调整后仍保留原生选区与撤销历史。
// API 移动/调整客户区不是物理拖动边缘的验收，也不读取其它应用窗口或用户剪贴板。
func TestNativeViewGeometryKeepsSearchEditing(t *testing.T) {
	if nsgotest.Target() != "windows" {
		t.Skip("需要 Windows 原生输入及撤销历史")
	}
	for _, phase := range []string{"移动", "调整尺寸"} {
		t.Run(phase, func(t *testing.T) {
			var view *core.Scope
			app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
				view = cx
				return launcher.View(cx, launcher.Options{Index: staticIndex(toolEntries())})
			}, nsgotest.Size(launcher.PanelOuterWidth, 360),
				nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop, ReduceMotion: true}))
			app.Type(queryField, "tool")
			requireQuery(t, app, "tool")
			// NSGo 的 Select 回退为左右键；启动器将这些键用于结果导航，
			// 因此用不与导航冲突的 Home/End 构造真实选区与独立删除记录。
			app.Key("ctrl+end")
			app.Key("Backspace")
			requireQuery(t, app, "too")
			app.Key("ctrl+home")
			app.Key("ctrl+shift+end")
			inputID := app.Find(queryField).ID

			if phase == "移动" {
				var want core.WindowFrame
				app.Post(func() {
					want = desktop.Frame(view)
					want.X += 24
					want.Move, want.Animated = true, false
					desktop.SetWindowFrame(view, want)
				})
				app.Settle()
				app.WaitUntil(2*time.Second, func() bool {
					var frame core.WindowFrame
					app.Post(func() { frame = desktop.Frame(view) })
					app.Settle()
					return frame.Move && math.Abs(float64(frame.X-want.X)) <= layoutTolerance
				})
			} else {
				app.Resize(960, 440)
			}
			after := app.Find(queryField)
			if after.ID != inputID || after.Text != "too" || !after.Focused {
				t.Fatalf("原生窗口变化丢失编辑状态：id=%d（期望 %d），文本=%q，焦点=%v",
					after.ID, inputID, after.Text, after.Focused)
			}
			// Input 没有订阅选区通知；模型的 Selection 不是原生回读。
			// 直接输入一个字符，必须替换仍保留的选区，而不是追加。
			app.Type(queryField, "x")
			requireQuery(t, app, "x")
			app.Key("ctrl+z")
			requireQuery(t, app, "too")
			// 前一条删除记录也必须保留，证明不只是最后一次编辑可以撤销。
			app.Key("ctrl+z")
			requireQuery(t, app, "tool")
		})
	}
}

// TestViewEnvironmentChangeKeepsPendingEdit 覆盖搜索帧之前的外观和显示环境重建。
// 这些是公开环境报告的无头时序测试，不替代系统主题、跨屏或 DPI 实测。
func TestViewEnvironmentChangeKeepsPendingEdit(t *testing.T) {
	if nsgotest.Target() != "" {
		t.Skip("此用例显式模拟环境更新与显示帧")
	}
	for _, environment := range []struct {
		name string
		env  core.Environment
	}{
		{name: "主题", env: core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop, Dark: true}},
		{name: "显示器", env: core.Environment{
			OS: core.OSWindows, Idiom: core.IdiomDesktop, DisplayID: "another-display",
			Displays: []core.DisplayInfo{{ID: "another-display", Scale: 1,
				VisibleFrame: core.Bounds{Size: core.Size{Width: 720, Height: 600}},
			}},
		}},
	} {
		for _, finish := range []string{"显示帧", "立即提交"} {
			t.Run(environment.name+"_"+finish, func(t *testing.T) {
				index := search.NewIndex([]search.Entry{{ID: "a", Title: "A"}, {ID: "ab", Title: "AB"}})
				var reads atomic.Int64
				var opened []string
				app := startView(t, launcher.Options{
					Index: func() *search.Index { reads.Add(1); return index },
					Open:  func(entry search.Entry) error { opened = append(opened, entry.ID); return nil },
				})
				app.Type(queryField, "a")
				requireOptions(t, app, "A", "AB")
				before := reads.Load()
				// Type 同时更新输入模型和编辑通知；Report 只发通知，不能模拟真实编辑值。
				app.Type(queryField, "b")
				app.SetEnvironment(environment.env)
				requireQuery(t, app, "ab")
				if reads.Load() != before {
					t.Fatal("视觉重建不应绕过搜索发布帧")
				}
				if finish == "显示帧" {
					requireOptions(t, app, "AB")
				}
				app.Key("Enter")
				if !slices.Equal(opened, []string{"ab"}) {
					t.Fatalf("重建后打开 = %q，期望只打开 ab", opened)
				}
			})
		}
	}
}

// TestViewContentSwitchDropsPendingEdit 保持离开搜索正文时丢弃未发布编辑的合同。
func TestViewContentSwitchDropsPendingEdit(t *testing.T) {
	var contentMode *core.Signal[bool]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		contentMode = core.NewSignal(cx, false)
		return launcher.View(cx, launcher.Options{
			SearchMode: func() bool { return !contentMode.Get() },
			Content: func() *launcher.Content {
				if contentMode.Get() {
					return &launcher.Content{Title: "设置", Body: core.Text{Content: "设置正文", TestID: "settings-body"}}
				}
				return nil
			},
		})
	}, nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
	}))
	app.Report(nsgotest.Event{Kind: nsgotest.EventChangeText, ID: app.Find(queryField).ID, Text: "ab", Count: 10})
	app.Post(func() { contentMode.Set(true) })
	app.Settle()
	app.Find("id:settings-body")
	app.Post(func() { contentMode.Set(false) })
	app.Settle()
	if field := app.Find(queryField); field.Text != "" {
		t.Fatalf("返回搜索时应丢弃切换正文前未发布的编辑，得到 %q", field.Text)
	}
	app.Key("Enter")
	if app.Exists(resultOptions) {
		t.Fatal("正文切换取消的旧帧不应在重新显示后发布结果")
	}
}

// TestViewHideReleasesInputSession 只约束输入会话的卸载/重建与状态保留，
// 真实微软输入法的隐藏恢复仍由独立系统输入验收，不能由 Compose/Commit 代替。
func TestViewHideReleasesInputSession(t *testing.T) {
	var visible *core.Signal[bool]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		visible = core.NewSignal(cx, true)
		return launcher.View(cx, launcher.Options{
			WindowVisible: visible.Get,
			Index:         staticIndex([]search.Entry{{ID: "settings", Title: "设置", Kind: search.Setting}}),
		})
	}, nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
	}))

	for _, composition := range []string{"", "shezhi"} {
		previous := app.Find(queryField)
		if composition != "" {
			app.Compose(queryField, composition)
			if app.Find(queryField).Input.Placeholder != "" {
				t.Fatal("组合期间不能保留提示词")
			}
		}
		app.Post(func() { visible.Set(false) })
		app.Settle()
		if app.Exists(queryField) {
			t.Fatal("隐藏后应卸载搜索 Input，不能继续保留旧原生输入会话")
		}
		app.Post(func() { visible.Set(true) })
		app.Settle()
		current := app.Find(queryField)
		if current == previous || current.Text != "" || !current.Focused || current.Input.Placeholder == "" {
			t.Fatal("重新唤起应创建空的、带提示词且有焦点的新输入会话")
		}
		app.Compose(queryField, "shezhi")
		app.Commit(queryField, "设置")
		requireQuery(t, app, "设置")
		requireOptions(t, app, "设置")
		if app.Find(queryField) != current {
			t.Fatal("普通组合和提交不能反复重建搜索 Input")
		}
		app.Key("Escape")
	}
}

func TestViewPanelDrawsOutlineAndShadow(t *testing.T) {
	_, window := startTransparentView(t, launcher.Options{})
	panel := window.Find(panelRoot)
	surface := window.Find(surfaceRoot)
	// painted 命中不能依赖材质的透明背景或阴影；只让卡片监听悬停，
	// 不扩大到外层留白，也不把容器变成会抢输入的点击/焦点控件。
	if !panel.Events.Has(nsgotest.EventMouseEnter) || surface.Events.Has(nsgotest.EventMouseEnter) {
		t.Fatal("指针命中监听必须限定在视觉卡片内")
	}
	if panel.Events.Has(nsgotest.EventPress) || panel.Props.FocusStop(panel.Events) {
		t.Fatal("卡片的指针监听不应捕获子控件点击或增加键盘焦点停靠点")
	}
	if panel.Style.Outline.Width <= 0 || panel.Style.Outline.Color == 0 {
		t.Fatalf("视觉卡片应有可见描边：%+v", panel.Style.Outline)
	}
	if panel.Style.Effects == nil || len(panel.Style.Effects.Shadows) == 0 {
		t.Fatal("透明窗口内应绘制卡片阴影")
	}
	shadow := panel.Style.Effects.Shadows[0]
	if shadow.Blur <= 0 || shadow.Color == 0 {
		t.Fatalf("卡片阴影应有模糊半径和颜色：%+v", shadow)
	}

	// 视觉内容保持设计宽度，增加的只是容纳阴影的透明窗口留白。
	if got := panel.Bounds().Size.Width; math.Abs(float64(got-launcher.PanelWidth)) > layoutTolerance {
		t.Fatalf("视觉卡片宽度 = %v pt，期望 %v pt", got, launcher.PanelWidth)
	}
	pb, sb := panel.Bounds(), surface.Bounds()
	if math.Abs(float64(sb.Size.Width-launcher.PanelOuterWidth)) > layoutTolerance {
		t.Fatalf("含阴影留白的窗口宽度 = %v pt，期望 %v pt", sb.Size.Width, launcher.PanelOuterWidth)
	}
	inset := float64(launcher.PanelShadowInset)
	if math.Abs(float64(pb.Origin.X-sb.Origin.X)-inset) > layoutTolerance ||
		math.Abs(float64(pb.Origin.Y-sb.Origin.Y)-inset) > layoutTolerance {
		t.Fatalf("卡片应距窗口边缘留出阴影空间：卡片 %v，窗口 %v", pb, sb)
	}
}

func TestViewHideClearsQueryKeepsRecent(t *testing.T) {
	var visible *core.Signal[bool]
	var opened []string
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		visible = core.NewSignal(cx, true)
		return launcher.View(cx, launcher.Options{
			Index:         staticIndex(toolEntries()),
			WindowVisible: visible.Get,
			Open: func(entry search.Entry) error {
				opened = append(opened, entry.ID)
				return nil
			},
		})
	}, nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
	}))

	app.Type(queryField, "tool")
	settleSearchFrame(app)
	app.Press(resultOptions + " Tool Atlas")
	if !slices.Equal(opened, []string{"atlas"}) {
		t.Fatalf("打开结果 = %q，期望 [atlas]", opened)
	}
	if text := app.Find(queryField).Text; text != "tool" {
		t.Fatalf("隐藏前查询 = %q，期望 tool", text)
	}

	// 模拟宿主的真实可见状态在成功后隐藏：只清空本次输入，不删除最近使用。
	app.Post(func() { visible.Set(false) })
	app.Settle()
	if app.Exists(queryField) {
		t.Fatal("隐藏后应卸载输入，不能保留旧会话")
	}
	requireSection(t, app, "最近使用")
	requireOptions(t, app, "Tool Atlas")
	requireSelected(t, app, "Tool Atlas")

	// 再次唤起仍为空查询，最近使用完整保留。
	app.Post(func() { visible.Set(true) })
	app.Settle()
	requireQuery(t, app, "")
	requireSection(t, app, "最近使用")
	requireOptions(t, app, "Tool Atlas")

	// 带着输入隐藏同样清空，但最近使用不变。
	app.Type(queryField, "tool")
	app.Post(func() { visible.Set(false) })
	app.Settle()
	if app.Exists(queryField) {
		t.Fatal("带输入隐藏后应释放旧会话")
	}
	app.Post(func() { visible.Set(true) })
	app.Settle()
	requireQuery(t, app, "")
	requireOptions(t, app, "Tool Atlas")
}

func TestViewKeepsKeyboardSelectionWhenIndexArrives(t *testing.T) {
	var source *core.Signal[*search.Index]
	var opened []string
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		source = core.NewSignal(cx, search.NewIndex(toolEntries()))
		return launcher.View(cx, launcher.Options{
			Index: source.Get,
			Open: func(entry search.Entry) error {
				opened = append(opened, entry.ID)
				return nil
			},
		})
	}, nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
	}))
	app.Type(queryField, "tool")
	app.Key("Tab")
	requireSelected(t, app, "Tool Atlas")

	// 新的精确匹配会改变顺序，但不能让 Enter 打开另一条结果。
	app.Post(func() {
		source.Set(search.NewIndex(append(toolEntries(), search.Entry{ID: "tool", Title: "Tool"})))
	})
	app.WaitUntil(time.Second, func() bool { return len(app.Query(resultOptions)) == 4 })
	requireOptions(t, app, "Tool", "Tool Alpha", "Tool Atlas", "Tool Beta")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Enter")
	if !slices.Equal(opened, []string{"atlas"}) {
		t.Fatalf("Open calls after the index update = %q, want [atlas]", opened)
	}
}

func TestViewSelectsFirstWhenIndexMovesSelectionOutsideCollapsedGrid(t *testing.T) {
	entries := gridEntries(collapsed)
	var source *core.Signal[*search.Index]
	var opened []string
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		source = core.NewSignal(cx, search.NewIndex(entries))
		return launcher.View(cx, launcher.Options{
			Index: source.Get,
			Open: func(entry search.Entry) error {
				opened = append(opened, entry.ID)
				return nil
			},
		})
	}, nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
	}))
	app.Type(queryField, "grid")
	app.Key("Shift+Tab")
	requireSelected(t, app, "Grid 18")

	// 新的精确匹配挤到首位，原选中项被移到折叠范围之外。
	app.Post(func() {
		next := append(slices.Clone(entries), search.Entry{ID: "grid", Title: "Grid"})
		source.Set(search.NewIndex(next))
	})
	app.WaitFor(expandButton, time.Second)
	if app.Exists(resultOptions + " Grid 18") {
		t.Fatal("折叠网格不应显示被挤到第三行的入口")
	}
	const exactMatch = resultOptions + ` "Grid"`
	requireSelected(t, app, "Grid")
	requireCardBackground(t, app.Find(exactMatch), core.RGB(lightSelectedRGB))

	// 不移动选中项，直接展开：旧项回来也不能夺回高亮或 Enter 目标。
	app.Press(expandButton)
	requireSelected(t, app, "Grid")
	requireCardBackground(t, app.Find(exactMatch), core.RGB(lightSelectedRGB))
	if app.Find(resultOptions+" Grid 18").Style.Background == core.RGB(lightSelectedRGB) {
		t.Fatal("重新出现的 Grid 18 不应有选中背景")
	}
	app.Key("Enter")
	if !slices.Equal(opened, []string{"grid"}) {
		t.Fatalf("异步更新并展开后 Enter 打开 %q，期望只打开首项 grid", opened)
	}
}

func TestViewOpensSelectionAndShowsRecent(t *testing.T) {
	var opened []string
	hidden := 0
	app := startView(t, launcher.Options{
		Index: staticIndex(toolEntries()),
		Open: func(entry search.Entry) error {
			opened = append(opened, entry.ID)
			return nil
		},
		Hide: func() { hidden++ },
	})

	app.Type(queryField, "tool")
	app.Key("Tab")
	requireSelected(t, app, "Tool Atlas")
	app.Key("Enter")
	if !slices.Equal(opened, []string{"atlas"}) {
		t.Fatalf("Open calls after Enter = %q, want [atlas]", opened)
	}

	// 点击未选中的结果，确保鼠标打开的是点击项，而不是键盘选中项。
	app.Press(resultOptions + " Tool Alpha")
	if !slices.Equal(opened, []string{"atlas", "alpha"}) {
		t.Fatalf("Open calls after pressing Tool Alpha = %q, want [atlas alpha]", opened)
	}

	app.Key("Escape")
	if got := app.Find(queryField).Text; got != "" || hidden != 0 {
		t.Fatalf("Escape with a query left text %q and called Hide %d times, want empty text and no calls", got, hidden)
	}
	if got := app.Find(resultList).Props.Label; got != "最近使用" {
		t.Fatalf("list label after clearing the query = %q, want 最近使用", got)
	}
	requireSection(t, app, "最近使用")
	requireGrid(t, app, columnsAt800, "Tool Alpha", "Tool Atlas")
	if app.Exists(expandButton) {
		t.Fatal("只有一行最近使用时不应出现展开按钮")
	}
	requireSelected(t, app, "Tool Alpha")

	// 再打开较早的记录，验证它移到首位且列表没有重复项。
	app.Press(resultOptions + " Tool Atlas")
	if !slices.Equal(opened, []string{"atlas", "alpha", "atlas"}) {
		t.Fatalf("Open calls after pressing Tool Atlas = %q, want [atlas alpha atlas]", opened)
	}
	requireOptions(t, app, "Tool Atlas", "Tool Alpha")

	app.Key("Escape")
	if hidden != 1 {
		t.Fatalf("Hide calls after Escape on an empty query = %d, want 1", hidden)
	}
}

func TestViewEscapeClearsWhitespaceBeforeHiding(t *testing.T) {
	hidden := 0
	app := startView(t, launcher.Options{Hide: func() { hidden++ }})
	app.Type(queryField, "  ")
	if got := app.Find(queryField).Text; got != "  " {
		t.Fatalf("query before Escape = %q, want two spaces", got)
	}
	requireCompactView(t, app)

	app.Key("Escape")
	if got := app.Find(queryField).Text; got != "" || hidden != 0 {
		t.Fatalf("first Escape left text %q and called Hide %d times, want empty text and no calls", got, hidden)
	}
	app.Key("Escape")
	if hidden != 1 {
		t.Fatalf("Hide calls after the second Escape = %d, want 1", hidden)
	}
}

func TestViewOpenFailureDoesNotAddRecent(t *testing.T) {
	const target = `C:\fixtures\private-launch-target.exe`
	var calls, hidden int
	app := startView(t, launcher.Options{
		Index: staticIndex([]search.Entry{{ID: "missing", Title: "Missing Tool", Target: target}}),
		Open: func(search.Entry) error {
			calls++
			return errors.New("cannot open " + target)
		},
		Hide: func() { hidden++ },
	})

	app.Type(queryField, "missing")
	app.Key("Enter")
	if calls != 1 {
		t.Fatalf("Open calls for a failing entry = %d, want 1", calls)
	}
	if hidden != 0 {
		t.Fatalf("打开失败不应隐藏启动器，Hide 被调用 %d 次", hidden)
	}
	app.Find(openError + ` >> text:"打开失败，请稍后重试"`)
	if app.Exists("text:private-launch-target.exe") {
		t.Fatal("the open error should not expose the target path")
	}

	app.Type(queryField, "z")
	settleSearchFrame(app)
	if app.Exists(openError) || app.Exists(resultList) || !app.Exists(emptyState+" >> text:未找到匹配结果") {
		t.Fatalf("a query with no matches should show only the search empty state:\n%s", app.Dump())
	}
	app.Key("Enter")
	if calls != 1 {
		t.Fatalf("Open calls after Enter with no results = %d, want 1", calls)
	}

	app.Key("Escape")
	requireQuery(t, app, "")
	// 打开失败后清空查询仍应回到紧凑搜索栏，不能出现失败项的历史记录。
	requireCompactView(t, app)
}

func TestViewOpenFailureKeepsLastCardInViewport(t *testing.T) {
	entries := gridEntries(64)
	last := entries[len(entries)-1]
	var opened []string
	app := startView(t, launcher.Options{
		Index: staticIndex(entries),
		Open: func(entry search.Entry) error {
			opened = append(opened, entry.ID)
			return errors.New("打开入口失败")
		},
	}, nsgotest.Size(launcher.PanelOuterWidth, 600))
	app.Type(queryField, "grid")
	settleSearchFrame(app)
	app.Press(expandButton)
	requireSelected(t, app, "Grid 01")

	// 只读布局：FindMounted 不会替启动器滚动，即使卡片尚在视口外。
	lastCard := resultOptions + " " + last.Title
	initial := app.Find(resultList).Bounds()
	if b := app.FindMounted(lastCard).Bounds(); b.Origin.Y < initial.Origin.Y+initial.Size.Height {
		t.Fatalf("测试前提：末项 %v 应完全在初始视口 %v 下方", b, initial)
	}
	app.Key("Shift+Tab")
	requireSelected(t, app, last.Title)
	viewport := app.Find(resultList)
	requireCardInViewport(t, app.FindMounted(lastCard), viewport)
	before := viewport.Bounds().Size.Height

	app.Key("Enter")
	if !slices.Equal(opened, []string{last.ID}) {
		t.Fatalf("反向循环后 Enter 打开 %q，期望只尝试 %s", opened, last.ID)
	}
	app.Find(openError + ` >> text:"打开失败，请稍后重试"`)
	requireSelected(t, app, last.Title)
	viewport = app.Find(resultList)
	if got := viewport.Bounds().Size.Height; got >= before {
		t.Fatalf("错误提示应挤占结果视口：提示前 %v pt，提示后 %v pt", before, got)
	}
	requireCardInViewport(t, app.FindMounted(lastCard), viewport)
}

func startView(t *testing.T, opts launcher.Options, testOptions ...nsgotest.Option) *nsgotest.App {
	t.Helper()
	// 同一组用例可无头运行，也可由 NSGo 挂载到 Windows 原生测试窗口。
	defaults := []nsgotest.Option{nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop, WindowTransparent: true,
	})}
	return nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return launcher.View(cx, opts)
	}, append(defaults, testOptions...)...)
}

// startTransparentView 创建真正透明的普通窗口，供卡片留白和阴影验收。
// 默认原生测试窗没有透明合成通道；环境标记或事后切换不能替代创建选项。
// 手动打开的窗口不是测试宿主的主表面，测试必须使用返回的 Surface 操作它。
func startTransparentView(t *testing.T, opts launcher.Options, testOptions ...nsgotest.Option) (*nsgotest.App, *nsgotest.Surface) {
	t.Helper()
	defaults := []nsgotest.Option{
		nsgotest.Size(launcher.PanelOuterWidth, 360),
		nsgotest.Environment(core.Environment{OS: core.OSWindows, Idiom: core.IdiomDesktop}),
	}
	app := nsgotest.StartApp(t, func(cx *core.Scope) {
		window := desktop.OpenWindow(cx, desktop.WindowOptions{
			Title: "启动器卡片测试", Transparent: true, NoShadow: true,
			TitleBar: desktop.TitleBarHidden, PointerEvents: desktop.WindowPointerPainted,
		}, func(view *core.Scope) core.Node {
			desktop.SetWindowControls(view, desktop.WindowControls{Hidden: true})
			return launcher.View(view, opts)
		})
		window.Focus()
	}, append(defaults, testOptions...)...)
	return app, app.Surface("title:启动器卡片测试")
}

// staticIndex 为固定测试数据只建立一次索引。
func staticIndex(entries []search.Entry) func() *search.Index {
	index := search.NewIndex(entries)
	return func() *search.Index { return index }
}

func toolEntries() []search.Entry {
	return []search.Entry{
		{ID: "alpha", Title: "Tool Alpha"},
		{ID: "atlas", Title: "Tool Atlas", Kind: search.Setting},
		{ID: "beta", Title: "Tool Beta"},
	}
}

func gridEntries(count int) []search.Entry {
	entries := make([]search.Entry, count)
	for i := range entries {
		entries[i] = search.Entry{
			ID:    fmt.Sprintf("grid-%02d", i+1),
			Title: fmt.Sprintf("Grid %02d", i+1),
		}
		if i < collapsed {
			entries[i].Keywords = []string{"grid filtered"}
		}
		switch i {
		case 0:
			entries[i].Icon = "wifi"
		case 1:
			entries[i].Icon = "paint-brush"
		}
	}
	return entries
}

func entryTitles(entries []search.Entry) []string {
	titles := make([]string, 0, len(entries))
	for _, entry := range entries {
		titles = append(titles, entry.Title)
	}
	return titles
}

func requireCompactView(t *testing.T, app *nsgotest.App) {
	t.Helper()
	app.Find(queryField)
	for _, selector := range []string{resultList, sectionTitle, expandButton, emptyState, openError, `text:"最近使用"`, `text:"暂无最近使用"`} {
		if app.Exists(selector) {
			t.Fatalf("紧凑搜索栏不应显示 %q：\n%s", selector, app.Dump())
		}
	}
}

func requireSection(t *testing.T, app *nsgotest.App, want string) {
	t.Helper()
	settleSearchFrame(app)
	if nsgotest.Target() != "" {
		app.WaitUntil(time.Second, func() bool { return app.Exists(sectionTitle) && app.Find(sectionTitle).Text == want })
	}
	if got := app.Find(sectionTitle).Text; got != want {
		t.Fatalf("分区标题 = %q，期望 %q", got, want)
	}
}

func requireQuery(t *testing.T, app *nsgotest.App, want string) {
	t.Helper()
	if field := app.Find(queryField); field.Text != want || !field.Focused {
		t.Fatalf("搜索框内容 = %q、焦点 = %t，期望内容 %q 且保留焦点", field.Text, field.Focused, want)
	}
}

// requireGrid 用公开节点布局验证行列，不依赖生产代码的网格实现或样式常量。
func requireGrid(t *testing.T, app *nsgotest.App, columns int, want ...string) {
	t.Helper()
	requireOptions(t, app, want...)
	requireGridLayout(t, app, columns, want...)
}

// gridView 让主表面与独立测试窗口复用同一套布局断言，不放宽验收。
type gridView interface {
	Find(string) *nsgotest.View
	Query(string) []*nsgotest.View
}

func requireGridLayout(t *testing.T, app gridView, columns int, want ...string) {
	t.Helper()
	app.Find(resultGrid)
	items := app.Query(resultGrid + " >> role:option")
	if len(items) != len(want) {
		t.Fatalf("网格有 %d 个可见项，期望 %d", len(items), len(want))
	}

	for i, item := range items {
		bounds := item.Bounds()
		column := i % columns
		rowStart := items[i-column].Bounds()
		columnStart := items[column].Bounds()
		if math.Abs(float64(bounds.Origin.X-columnStart.Origin.X)) > layoutTolerance ||
			math.Abs(float64(bounds.Origin.Y-rowStart.Origin.Y)) > layoutTolerance {
			t.Fatalf("第 %d 个入口 %q 未对齐所在行列：%v", i+1, want[i], bounds)
		}
		if i > 0 {
			previous := items[i-1].Bounds()
			if column == 0 {
				if bounds.Origin.Y < previous.Origin.Y+previous.Size.Height-layoutTolerance {
					t.Fatalf("第 %d 个入口 %q 应另起一行：%v，前一项 %v", i+1, want[i], bounds, previous)
				}
			} else if bounds.Origin.X < previous.Origin.X+previous.Size.Width-layoutTolerance {
				t.Fatalf("第 %d 个入口 %q 应在前一项右侧：%v，前一项 %v", i+1, want[i], bounds, previous)
			}
		}
		icon := app.Find(resultOptions + " " + want[i] + " >> " + entryIcon)
		if b := icon.Bounds(); b.Size.Width <= 0 || b.Size.Height <= 0 || len(icon.Ops) == 0 {
			t.Fatalf("入口 %q 的图标没有绘制：尺寸 %v，绘图操作数 %d", want[i], b.Size, len(icon.Ops))
		}
	}
}

// requireCardInViewport 比较卡片和结果区在同一坐标系中的边界，包含实际滚动偏移。
func requireCardInViewport(t *testing.T, card, viewport *nsgotest.View) {
	t.Helper()
	b, v := card.Bounds(), viewport.Bounds()
	if b.Size.Width <= 0 || b.Size.Height <= 0 ||
		b.Origin.X < v.Origin.X-layoutTolerance || b.Origin.X+b.Size.Width > v.Origin.X+v.Size.Width+layoutTolerance ||
		b.Origin.Y < v.Origin.Y-layoutTolerance || b.Origin.Y+b.Size.Height > v.Origin.Y+v.Size.Height+layoutTolerance {
		t.Fatalf("卡片 %q 的边界 %v 未完整落在结果视口 %v 内", card.Props.Label, b, v)
	}
}

// requireCardBackground 读取提交给渲染器的背景色，而非无障碍选中属性。
func requireCardBackground(t *testing.T, card *nsgotest.View, want core.Color) {
	t.Helper()
	if got := card.Style.Background; got != want {
		t.Fatalf("卡片 %q 的背景色 = %#08x，期望 %#08x", card.Props.Label, uint32(got), uint32(want))
	}
}

// settleSearchFrame 显式推进无头显示帧；原生宿主由真实显示时钟驱动，只等待提交静止。
// nsgotest.Settle 不主动运行应用请求的帧，不能用它代替搜索发布帧。
func settleSearchFrame(app *nsgotest.App) {
	if nsgotest.Target() == "" {
		app.FrameAt(time.Time{})
	} else {
		app.Settle()
	}
}

func requireOptions(t *testing.T, app *nsgotest.App, want ...string) {
	t.Helper()
	settleSearchFrame(app)
	labels := func() []string {
		var got []string
		for _, row := range app.Query(resultOptions) {
			got = append(got, row.Props.Label)
		}
		return got
	}
	if nsgotest.Target() != "" {
		// 原生 Settle 只等挂载静止，不保证平台已交付应用请求的显示帧。
		app.WaitUntil(time.Second, func() bool { return slices.Equal(labels(), want) })
	}
	if got := labels(); !slices.Equal(got, want) {
		t.Fatalf("visible options = %q, want %q", got, want)
	}
}

func requireSelected(t *testing.T, app *nsgotest.App, want string) {
	t.Helper()
	settleSearchFrame(app)
	var got []string
	for _, row := range app.Query(resultOptions) {
		if row.Props.Selected {
			got = append(got, row.Props.Label)
		}
	}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("selected options = %q, want only %q", got, want)
	}
}

func TestViewPastesIntoCurrentEdit(test *testing.T) {
	var pasted []core.PasteEvent
	app := startView(test, launcher.Options{
		Index:          staticIndex(nil),
		PasteClipboard: func(event core.PasteEvent) { pasted = append(pasted, event) },
	})
	app.Type(queryField, "前😀旧后")
	app.Select(queryField, 3, 4)
	app.Paste(queryField, core.PasteEvent{Text: "新🌟\r\n行\n"})
	requireQuery(test, app, "前😀新🌟 行后")
	if got := app.Find(queryField).Selection; got != (core.TextRange{Start: 8, End: 8}) {
		test.Fatalf("粘贴后光标 = %+v", got)
	}
	app.Paste(queryField, core.PasteEvent{Text: "!"})
	requireQuery(test, app, "前😀新🌟 行!后")
	app.Select(queryField, 0, 10)
	app.Paste(queryField, core.PasteEvent{Text: " "})
	app.Paste(queryField, core.PasteEvent{Text: "补充"})
	requireQuery(test, app, " 补充")
	app.Compose(queryField, "shuru")
	app.Paste(queryField, core.PasteEvent{Text: "候选期间"})
	app.Compose(queryField, "")
	requireQuery(test, app, " 补充")
	if len(pasted) != 0 {
		test.Fatal("普通编辑进入了剪贴板匹配")
	}
	app.Clear(queryField)
	app.Paste(queryField, core.PasteEvent{Text: "  原文\r\n保留 "})
	requireQuery(test, app, "")
	if len(pasted) != 1 || pasted[0].Text != "  原文\r\n保留 " {
		test.Fatal("空输入粘贴未保留文本原文")
	}
}

// TestViewShowsClipboardContextEntries 验证剪贴板内容匹配入口在空查询下优先展示，
// 并把输入上下文随打开请求交给宿主。
func TestViewShowsClipboardContextEntries(t *testing.T) {
	contextEntries := []search.Entry{{
		ID: "plugin:dev.example.ocr#ocr", Title: "识别截图", Kind: search.Plugin,
		Input: &search.Input{ImagePNG: []byte{1, 2, 3}},
	}}
	opened := make(chan search.Entry, 1)
	shown := 0
	app := startView(t, launcher.Options{
		Index:          staticIndex(nil),
		ContextEntries: func() []search.Entry { return contextEntries },
		WindowVisible:  func() bool { return true },
		OnShown:        func() { shown++ },
		Open:           func(entry search.Entry) error { opened <- entry; return nil },
	})
	app.WaitUntil(time.Second, func() bool { return shown > 0 })
	requireSection(t, app, "最佳匹配")
	app.Press(resultOptions + " " + `"识别截图"`)
	select {
	case entry := <-opened:
		if entry.Input == nil || len(entry.Input.ImagePNG) != 3 {
			t.Fatalf("打开请求丢失剪贴板输入：%+v", entry.Input)
		}
	case <-time.After(time.Second):
		t.Fatal("剪贴板匹配入口没有打开")
	}
}

// TestViewShowsClipboardPreviewChip 验证搜索栏左侧显示剪贴板图片缩略图与文件名。
func TestViewShowsClipboardPreviewChip(t *testing.T) {
	var preview *core.Signal[*search.Input]
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		preview = core.NewSignal(cx, &search.Input{ImagePNG: []byte{0x89, 0x50, 0x4E, 0x47}})
		return launcher.View(cx, launcher.Options{Index: staticIndex(nil), ClipboardPreview: preview.Get})
	}, nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop, WindowTransparent: true,
	}))
	app.Find("id:launcher-clipboard-image")
	if app.Find("id:launcher-query").Bounds().Origin.X == 0 {
		t.Fatal("图片缩略图没有占据搜索栏左侧")
	}

	app.Post(func() {
		preview.Set(&search.Input{Files: []search.InputFile{{Name: "report.pdf", Path: "C:/report.pdf"}}})
	})
	app.Settle()
	if got := app.Find("id:launcher-clipboard-file-name").Text; got != "report.pdf" {
		t.Fatalf("文件名 = %q", got)
	}
}

// TestViewClipboardWithoutPluginsShowsEmptyHint 验证剪贴板有内容但没有匹配插件时
// 显示明确提示，而不是回落到最近使用。
func TestViewClipboardWithoutPluginsShowsEmptyHint(t *testing.T) {
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		recent := core.NewSignalFunc(cx, []search.Entry{{ID: "recent-entry", Title: "最近使用项", Kind: search.Application}}, nil)
		return launcher.View(cx, launcher.Options{
			Index:           staticIndex(recent.GetUntracked()),
			Recent:          recent,
			ContextEntries:  func() []search.Entry { return nil },
			ClipboardActive: func() bool { return true },
		})
	}, nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop, WindowTransparent: true,
	}))
	if !app.Exists("id:launcher-clipboard-empty") {
		t.Fatal("缺少剪贴板无匹配插件提示")
	}
	if app.Exists(`role:option "最近使用项"`) {
		t.Fatal("剪贴板内容存在时仍回落到最近使用")
	}
	app.Type(queryField, "最近")
	app.WaitFor(emptyState, time.Second)
	if app.Exists(resultOptions) {
		t.Fatal("无可用插件时，二次筛选不应退回普通结果")
	}
}

// TestViewEscapeDismissesClipboard 验证 Esc 先退出剪贴板粘贴态，且不隐藏窗口。
func TestViewEscapeDismissesClipboard(t *testing.T) {
	active := true
	hidden := 0
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return launcher.View(cx, launcher.Options{
			Index: staticIndex(nil),
			ContextEntries: func() []search.Entry {
				if active {
					return []search.Entry{{ID: "plugin:x#ocr", Title: "识别", Kind: search.Plugin}}
				}
				return nil
			},
			ClipboardActive:  func() bool { return active },
			DismissClipboard: func() { active = false },
			Hide:             func() { hidden++ },
		})
	}, nsgotest.Size(launcher.PanelOuterWidth, 360), nsgotest.Environment(core.Environment{
		OS: core.OSWindows, Idiom: core.IdiomDesktop, WindowTransparent: true,
	}))
	app.Key("Escape")
	if active {
		t.Fatal("Esc 没有退出剪贴板粘贴态")
	}
	if hidden != 0 {
		t.Fatalf("退出粘贴态时隐藏了窗口 %d 次", hidden)
	}
}

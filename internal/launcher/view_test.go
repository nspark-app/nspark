package launcher_test

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"testing"
	"time"

	_ "github.com/nsgo-dev/nsgo" // 链接 NSGo 的原生测试宿主。
	"github.com/nsgo-dev/nsgo/core"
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

	lightSelectedRGB = 0xEAE3E2
	lightHoverRGB    = 0xF1E9E8
	layoutTolerance  = 1 // 允许显示缩放产生的亚像素取整。
)

// TestMain 将原生目标的测试交给 NSGo 测试宿主；普通 go test 仍使用无头模式。
func TestMain(m *testing.M) { nsgotest.Main(m) }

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
	app := startView(t, launcher.Options{Index: staticIndex(entries)},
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
	app.Type(queryField, "grid")
	requireGrid(t, app, columns, entryTitles(entries)[:2*columns]...)
	app.Find(expandButton + ` >> text:"展开 (20)"`)
	viewport := app.Find(resultList)
	gridWidth, viewportWidth := app.Find(resultGrid).Bounds().Size.Width, viewport.Bounds().Size.Width
	if math.Abs(float64(gridWidth-visualWidth)) > layoutTolerance || math.Abs(float64(viewportWidth-visualWidth)) > layoutTolerance {
		t.Fatalf("网格和视口宽度 = %v、%v pt，期望均为 %v pt", gridWidth, viewportWidth, visualWidth)
	}
	// 视觉内容加两侧留白正好占满工作区。
	if got := app.Find(surfaceRoot).Bounds().Size.Width; math.Abs(float64(got-width)) > layoutTolerance {
		t.Fatalf("含阴影留白的窗口宽度 = %v pt，期望 %v pt", got, width)
	}
	for _, card := range app.Query(resultOptions) {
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
	app := startView(t, launcher.Options{Index: staticIndex([]search.Entry{{
		ID: "datetime", Title: "日期和时间", Kind: search.Setting,
	}})})
	app.Compose(queryField, "shijianshijianshijian")
	if app.Find("id:launcher-query-region").Bounds().Size.Width <= 150 {
		t.Fatal("组合文本未扩展输入宽度")
	}
	if app.Find(queryField).Text != "" || app.Exists(resultOptions) {
		t.Fatal("未提交组合文本进入了搜索")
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

func TestViewPanelDrawsOutlineAndShadow(t *testing.T) {
	app := startView(t, launcher.Options{})
	panel := app.Find(panelRoot)
	surface := app.Find(surfaceRoot)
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
	if got := app.Find(queryField).Text; got != "" {
		t.Fatalf("隐藏后查询 = %q，期望为空", got)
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
	if got := app.Find(queryField).Text; got != "" {
		t.Fatalf("带输入隐藏后查询 = %q，期望为空", got)
	}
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
		OS: core.OSWindows, Idiom: core.IdiomDesktop,
	})}
	return nsgotest.Start(t, func(cx *core.Scope) core.Node {
		return launcher.View(cx, opts)
	}, append(defaults, testOptions...)...)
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

func requireOptions(t *testing.T, app *nsgotest.App, want ...string) {
	t.Helper()
	var got []string
	for _, row := range app.Query(resultOptions) {
		got = append(got, row.Props.Label)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("visible options = %q, want %q", got, want)
	}
}

func requireSelected(t *testing.T, app *nsgotest.App, want string) {
	t.Helper()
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

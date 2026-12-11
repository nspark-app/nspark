package settings

import (
	"errors"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

const (
	// DefaultAutoPaste 与 ZTools 默认一致：唤起时自动带入最近 3 秒内复制的内容。
	DefaultAutoPaste = 3 * time.Second
	// autoPasteStorageKey 以秒为单位保存窗口；默认值通过删除键表示。
	autoPasteStorageKey = "clipboard.autopaste"
	// autoPasteSaveFailedMessage 是固定的保存失败提示。
	autoPasteSaveFailedMessage = "设置保存失败，请稍后重试"
)

// errInvalidAutoPaste 表示自动粘贴窗口不在固定选项内。
var errInvalidAutoPaste = errors.New("settings: invalid auto paste window")

type autoPasteOption struct {
	window time.Duration
	title  string
}

// autoPasteOptions 与界面展示顺序一致；0 表示关闭自动粘贴。
var autoPasteOptions = [...]autoPasteOption{
	{window: 0, title: "关闭"},
	{window: time.Second, title: "1 秒内"},
	{window: 3 * time.Second, title: "3 秒内"},
	{window: 5 * time.Second, title: "5 秒内"},
	{window: 10 * time.Second, title: "10 秒内"},
}

// autoPasteKey 返回窗口对应的持久化秒数；非固定选项返回 false。
func autoPasteKey(window time.Duration) (string, bool) {
	for _, option := range autoPasteOptions {
		if option.window == window {
			return strconv.FormatInt(int64(window/time.Second), 10), true
		}
	}
	return "", false
}

// parseAutoPaste 解析持久化秒数；未知或损坏的值返回 false。
func parseAutoPaste(value string) (time.Duration, bool) {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	window := time.Duration(seconds) * time.Second
	if _, ok := autoPasteKey(window); !ok {
		return 0, false
	}
	return window, true
}

// ReadSavedAutoPaste 读取自动粘贴窗口；缺失、读失败或数据异常回到默认。
func ReadSavedAutoPaste(cx *core.Scope) time.Duration {
	value, _ := cx.Storage().GetItem(autoPasteStorageKey)
	if window, ok := parseAutoPaste(value); ok {
		return window
	}
	return DefaultAutoPaste
}

// SaveAutoPaste 提交固定选项，失败保留旧值；默认值通过删除键表示。
func SaveAutoPaste(cx *core.Scope, window time.Duration) error {
	key, ok := autoPasteKey(window)
	if !ok {
		return errInvalidAutoPaste
	}
	storage := cx.Storage()
	if window == DefaultAutoPaste {
		storage.RemoveItem(autoPasteStorageKey)
		return storage.Err()
	}
	if err := storage.SetItem(autoPasteStorageKey, key); err != nil {
		return err
	}
	return storage.Err()
}

// autoPasteRow 绘制“自动粘贴剪贴板内容”下拉；保存失败保留原选择。
func autoPasteRow(scope *core.Scope, options AutoPasteOptions, colors settingsTheme) core.Node {
	available := options.Value != nil && options.Change != nil
	saveErr := core.NewSignal(scope, "")

	items := make([]base.SelectItem, len(autoPasteOptions))
	for index, option := range autoPasteOptions {
		key, _ := autoPasteKey(option.window)
		items[index] = base.SelectItem{Value: key, Title: option.title}
	}
	value := func() *string {
		if !available {
			return nil
		}
		key, ok := autoPasteKey(options.Value())
		if !ok {
			return nil
		}
		return &key
	}

	return core.View{
		Style: core.Style{Direction: core.Column, Gap: 6},
		Children: []core.Node{
			core.View{
				Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 16},
				Children: []core.Node{
					core.View{
						Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1},
						Children: []core.Node{
							core.Text{Content: "自动粘贴剪贴板内容", Style: core.Style{Color: colors.text, FontSize: 14}},
							core.Text{Content: "唤起时带入最近复制的文字、图片或文件；关闭后仍需手动粘贴",
								Style: core.Style{Color: colors.subtle, FontSize: 12}},
						},
					},
					base.Select{
						TestID: "app-settings-auto-paste", Label: "自动粘贴剪贴板内容",
						Items:    func() []base.SelectItem { return items },
						Value:    value,
						Disabled: func() bool { return !available },
						OnChange: func(next *string) {
							if !available || next == nil {
								return
							}
							window, ok := parseAutoPaste(*next)
							if !ok {
								return
							}
							if err := SaveAutoPaste(scope, window); err != nil {
								saveErr.Set(autoPasteSaveFailedMessage)
								return
							}
							scope.Batch(func() {
								options.Change(window)
								saveErr.Set("")
							})
						},
						Trigger: core.View{
							Style: core.Style{
								Direction: core.Row, AlignItems: core.AlignCenter,
								JustifyContent: core.JustifySpaceBetween, FlexGrow: 1,
							},
							Children: []core.Node{
								core.Text{
									TestID:      "app-settings-auto-paste-value",
									ContentFunc: func() string { return autoPasteTriggerTitle(options.Value, available) },
									Style:       core.Style{Color: colors.text, FontSize: 13},
								},
								core.Text{Content: "▾", Style: core.Style{Color: colors.subtle, FontSize: 11}},
							},
						},
						Style: core.Style{
							Width: core.Pt(150), Height: core.Pt(32), Direction: core.Row,
							AlignItems: core.AlignCenter, Padding: core.Symmetric(0, 10),
							Background: colors.control, BorderWidth: 1, BorderColor: colors.border,
							CornerRadius: 6, FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
						},
						StyleFunc: colors.controlStyle,
						Offset:    4,
						PopupStyle: core.Style{
							Background: colors.card, BorderWidth: 1, BorderColor: colors.border,
							CornerRadius: 6, Padding: core.All(4),
						},
						PopupStyleFunc: colors.popupStyle,
						ListStyle:      core.Style{MaxHeight: core.Pt(240)},
						ItemStyleFunc:  colors.itemStyle,
						ItemStyle: core.Style{
							Height: core.Pt(30), Direction: core.Row, AlignItems: core.AlignCenter,
							Padding: core.Symmetric(0, 10), CornerRadius: 4, Color: colors.text,
							FontSize: 13, Hover: &core.Style{Background: colors.hover},
							Focus: &core.Style{Background: colors.hover},
							Selected: &core.Style{Background: colors.selected},
						},
					},
				},
			},
			core.Dynamic(func(*core.Scope) core.Node {
				if !available {
					return core.Text{
						TestID: "app-settings-auto-paste-status", Content: "自动粘贴设置不可用",
						Style: core.Style{Color: colors.subtle, FontSize: 12},
					}
				}
				message := saveErr.Get()
				if message == "" {
					return nil
				}
				return core.Text{
					TestID: "app-settings-auto-paste-error", Role: core.RoleAlert, Content: message,
					Style: core.Style{Color: colors.danger, FontSize: 12},
				}
			}),
		},
	}
}

// autoPasteTriggerTitle 返回下拉当前显示名称；不可用时显示“不可用”。
func autoPasteTriggerTitle(value func() time.Duration, available bool) string {
	if !available {
		return "不可用"
	}
	window := value()
	for _, option := range autoPasteOptions {
		if option.window == window {
			return option.title
		}
	}
	return autoPasteOptions[2].title
}

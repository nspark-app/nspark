package settings

import (
	"errors"
	"strconv"
	"time"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

const (
	// DefaultPluginRecovery 是插件失焦隐藏后保留会话的默认期限。
	DefaultPluginRecovery = 5 * time.Minute
	// pluginRecoveryStorageKey 以秒为单位保存所选期限；默认值通过删除键表示。
	pluginRecoveryStorageKey = "plugin.recovery"
	// pluginRecoverySaveFailedMessage 是固定的保存失败提示，不包含存储细节。
	pluginRecoverySaveFailedMessage = "设置保存失败，请稍后重试"
)

// errInvalidPluginRecovery 表示恢复期不在界面提供的固定选项内。
var errInvalidPluginRecovery = errors.New("settings: invalid plugin recovery")

// pluginRecoveryOption 是恢复期下拉的一项，秒数为持久化值。
type pluginRecoveryOption struct {
	duration time.Duration
	title    string
}

// pluginRecoveryOptions 与界面展示顺序一致；0 表示隐藏后立即关闭。
var pluginRecoveryOptions = [...]pluginRecoveryOption{
	{duration: 0, title: "立即关闭"},
	{duration: time.Minute, title: "1 分钟"},
	{duration: 5 * time.Minute, title: "5 分钟"},
	{duration: 15 * time.Minute, title: "15 分钟"},
	{duration: 30 * time.Minute, title: "30 分钟"},
}

// pluginRecoveryKey 返回期限对应的持久化值；非固定选项返回 false。
func pluginRecoveryKey(value time.Duration) (string, bool) {
	for _, option := range pluginRecoveryOptions {
		if option.duration == value {
			return strconv.FormatInt(int64(value/time.Second), 10), true
		}
	}
	return "", false
}

// pluginRecoveryTitle 返回期限的显示名称；异常值回到默认选项。
func pluginRecoveryTitle(value time.Duration) string {
	for _, option := range pluginRecoveryOptions {
		if option.duration == value {
			return option.title
		}
	}
	return "5 分钟"
}

// parsePluginRecovery 解析持久化秒数；未知或损坏的值返回 false。
func parsePluginRecovery(value string) (time.Duration, bool) {
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	duration := time.Duration(seconds) * time.Second
	if _, ok := pluginRecoveryKey(duration); !ok {
		return 0, false
	}
	return duration, true
}

// ReadSavedPluginRecovery 读取已保存的恢复期；缺失、读失败或数据异常回到默认。
// 最近一次写失败不会抹掉可读的旧值，不能仅凭 Storage.Err 推断配置缺失。
func ReadSavedPluginRecovery(cx *core.Scope) time.Duration {
	value, _ := cx.Storage().GetItem(pluginRecoveryStorageKey)
	if duration, ok := parsePluginRecovery(value); ok {
		return duration
	}
	return DefaultPluginRecovery
}

// SavePluginRecovery 将固定选项提交给应用私有 KV，失败保留旧值。
// 默认值通过删除键表示；NSGo 的文件后端异步落盘，接口接受不等于已验证同步持久化。
func SavePluginRecovery(cx *core.Scope, value time.Duration) error {
	key, ok := pluginRecoveryKey(value)
	if !ok {
		return errInvalidPluginRecovery
	}
	storage := cx.Storage()
	if value == DefaultPluginRecovery {
		storage.RemoveItem(pluginRecoveryStorageKey)
		return storage.Err()
	}
	if err := storage.SetItem(pluginRecoveryStorageKey, key); err != nil {
		return err
	}
	return storage.Err()
}

// pluginRecoveryRow 绘制“插件隐藏后保留”下拉；保存失败时保留原选择并显示固定原因。
// 宿主未注入完整动作时保留可发现但禁用的入口，不伪造可保存状态。
func pluginRecoveryRow(scope *core.Scope, options PluginRecoveryOptions, colors settingsTheme) core.Node {
	available := options.Value != nil && options.Change != nil
	saveErr := core.NewSignal(scope, "")

	items := make([]base.SelectItem, len(pluginRecoveryOptions))
	for index, option := range pluginRecoveryOptions {
		key, _ := pluginRecoveryKey(option.duration)
		items[index] = base.SelectItem{Value: key, Title: option.title}
	}
	value := func() *string {
		if !available {
			return nil
		}
		key, ok := pluginRecoveryKey(options.Value())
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
							core.Text{Content: "插件隐藏后保留", Style: core.Style{Color: colors.text, FontSize: 14}},
							core.Text{Content: "失焦隐藏后保留插件会话的时间，立即关闭不保留状态",
								Style: core.Style{Color: colors.subtle, FontSize: 12}},
						},
					},
					base.Select{
						TestID: "app-settings-plugin-recovery", Label: "插件隐藏后保留",
						Items:    func() []base.SelectItem { return items },
						Value:    value,
						Disabled: func() bool { return !available },
						OnChange: func(next *string) {
							if !available || next == nil {
								return
							}
							duration, ok := parsePluginRecovery(*next)
							if !ok {
								return
							}
							// 先提交存储；失败时不改变宿主正在使用的期限。
							if err := SavePluginRecovery(scope, duration); err != nil {
								saveErr.Set(pluginRecoverySaveFailedMessage)
								return
							}
							scope.Batch(func() {
								options.Change(duration)
								saveErr.Set("")
							})
						},
						Trigger: core.View{
							Style: core.Style{
								Direction:      core.Row,
								AlignItems:     core.AlignCenter,
								JustifyContent: core.JustifySpaceBetween,
								FlexGrow:       1,
							},
							Children: []core.Node{
								core.Text{
									TestID:      "app-settings-plugin-recovery-value",
									ContentFunc: func() string { return pluginRecoveryTriggerTitle(options.Value, available) },
									Style:       core.Style{Color: colors.text, FontSize: 13},
								},
								core.Text{Content: "▾", Style: core.Style{Color: colors.subtle, FontSize: 11}},
							},
						},
						Style: core.Style{
							Width:        core.Pt(150),
							Height:       core.Pt(32),
							Direction:    core.Row,
							AlignItems:   core.AlignCenter,
							Padding:      core.Symmetric(0, 10),
							Background:   colors.control,
							BorderWidth:  1,
							BorderColor:  colors.border,
							CornerRadius: 6,
							FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
						},
						StyleFunc: colors.controlStyle,
						Offset:    4,
						PopupStyle: core.Style{
							Background:   colors.card,
							BorderWidth:  1,
							BorderColor:  colors.border,
							CornerRadius: 6,
							Padding:      core.All(4),
						},
						PopupStyleFunc: colors.popupStyle,
						ListStyle:      core.Style{MaxHeight: core.Pt(240)},
						ItemStyleFunc:  colors.itemStyle,
						ItemStyle: core.Style{
							Height:       core.Pt(30),
							Direction:    core.Row,
							AlignItems:   core.AlignCenter,
							Padding:      core.Symmetric(0, 10),
							CornerRadius: 4,
							Color:        colors.text,
							FontSize:     13,
							Hover:        &core.Style{Background: colors.hover},
							Focus:        &core.Style{Background: colors.hover},
							Selected:     &core.Style{Background: colors.selected},
						},
					},
				},
			},
			core.Dynamic(func(*core.Scope) core.Node {
				if !available {
					return core.Text{
						TestID: "app-settings-plugin-recovery-status", Content: "插件恢复期设置不可用",
						Style: core.Style{Color: colors.subtle, FontSize: 12},
					}
				}
				message := saveErr.Get()
				if message == "" {
					return nil
				}
				return core.Text{
					TestID: "app-settings-plugin-recovery-error", Role: core.RoleAlert, Content: message,
					Style: core.Style{Color: colors.danger, FontSize: 12},
				}
			}),
		},
	}
}

// pluginRecoveryTriggerTitle 在可用时显示当前期限，不可用时明确说明入口状态。
func pluginRecoveryTriggerTitle(value func() time.Duration, available bool) string {
	if !available || value == nil {
		return "不可用"
	}
	return pluginRecoveryTitle(value())
}

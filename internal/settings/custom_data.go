package settings

import (
	"context"
	"errors"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/syncdata"
)

func customDataPage(scope *core.Scope, options CustomDataOptions, colors settingsTheme) core.Node {
	pageContext := scope.Context()
	commandID := core.NewSignal(scope, syncdata.NewID())
	commandName := core.NewSignal(scope, "")
	commandTrigger := core.NewSignal(scope, "")
	commandAction := core.NewSignal(scope, "")
	commandEnabled := core.NewSignal(scope, true)
	commandEditing := core.NewSignal(scope, false)
	aliasID := core.NewSignal(scope, syncdata.NewID())
	aliasValue := core.NewSignal(scope, "")
	aliasTarget := core.NewSignal(scope, "")
	aliasEnabled := core.NewSignal(scope, true)
	aliasEditing := core.NewSignal(scope, false)
	secretID := core.NewSignal(scope, syncdata.NewID())
	secretKind := core.NewSignal(scope, "token")
	secretValue := core.NewSignal(scope, "")
	secretEditing := core.NewSignal(scope, false)
	pendingDelete := core.NewSignal(scope, "")
	status := core.NewSignal(scope, "")

	state := func() CustomDataState {
		if options.State == nil {
			return CustomDataState{}
		}
		return options.State()
	}
	resetCommand := func() {
		scope.Batch(func() {
			commandID.Set(syncdata.NewID())
			commandName.Set("")
			commandTrigger.Set("")
			commandAction.Set("")
			commandEnabled.Set(true)
			commandEditing.Set(false)
		})
	}
	resetAlias := func() {
		scope.Batch(func() {
			aliasID.Set(syncdata.NewID())
			aliasValue.Set("")
			aliasTarget.Set("")
			aliasEnabled.Set(true)
			aliasEditing.Set(false)
		})
	}
	resetSecret := func() {
		scope.Batch(func() {
			secretID.Set(syncdata.NewID())
			secretKind.Set("token")
			secretValue.Set("")
			secretEditing.Set(false)
		})
	}
	finish := func(err error, success string, reset func()) {
		if scope.Disposed() {
			return
		}
		if err != nil {
			status.Set(customDataErrorText(err))
			return
		}
		if reset != nil {
			reset()
		}
		pendingDelete.Set("")
		status.Set(success)
	}
	load := func() {
		if options.Load == nil || state().Busy {
			return
		}
		status.Set("正在读取本机加密数据…")
		options.Load(pageContext, func(err error) {
			if scope.Disposed() {
				return
			}
			if err != nil {
				status.Set(customDataErrorText(err))
				return
			}
			status.Set("本机数据已加载；秘密值不会显示在列表中")
		})
	}
	if options.State != nil && options.Load != nil {
		current := state()
		if !current.Ready && !current.Busy {
			scope.Post(func() {
				if !scope.Disposed() {
					load()
				}
			})
		}
	}

	commandSubmit := func() {
		current := state()
		command := syncdata.Command{
			ID: commandID.GetUntracked(), Name: commandName.GetUntracked(),
			Trigger: commandTrigger.GetUntracked(), Action: commandAction.GetUntracked(), Enabled: commandEnabled.GetUntracked(),
		}
		if commandEditing.GetUntracked() {
			if options.UpdateCommand == nil {
				status.Set("指令编辑功能不可用")
				return
			}
			status.Set("正在保存指令…")
			options.UpdateCommand(pageContext, current.View.Revision, command, func(err error) {
				finish(err, "指令已保存", resetCommand)
			})
			return
		}
		if options.CreateCommand == nil {
			status.Set("指令管理功能不可用")
			return
		}
		status.Set("正在添加指令…")
		options.CreateCommand(pageContext, current.View.Revision, command, func(err error) {
			finish(err, "指令已添加", resetCommand)
		})
	}
	aliasSubmit := func() {
		current := state()
		alias := syncdata.Alias{
			ID: aliasID.GetUntracked(), Alias: aliasValue.GetUntracked(),
			Target: aliasTarget.GetUntracked(), Enabled: aliasEnabled.GetUntracked(),
		}
		if aliasEditing.GetUntracked() {
			if options.UpdateAlias == nil {
				status.Set("别名编辑功能不可用")
				return
			}
			status.Set("正在保存别名…")
			options.UpdateAlias(pageContext, current.View.Revision, alias, func(err error) {
				finish(err, "别名已保存", resetAlias)
			})
			return
		}
		if options.CreateAlias == nil {
			status.Set("别名管理功能不可用")
			return
		}
		status.Set("正在添加别名…")
		options.CreateAlias(pageContext, current.View.Revision, alias, func(err error) {
			finish(err, "别名已添加", resetAlias)
		})
	}
	secretSubmit := func() {
		current := state()
		secret := syncdata.Secret{
			ID: secretID.GetUntracked(), Kind: secretKind.GetUntracked(), Value: secretValue.GetUntracked(),
		}
		secretValue.Set("")
		update := secretEditing.GetUntracked()
		if update && options.UpdateSecret == nil || !update && options.CreateSecret == nil {
			secret.Value = ""
			status.Set("秘密管理功能不可用")
			return
		}
		status.Set("正在保存秘密…")
		done := func(err error) {
			secret.Value = ""
			finish(err, "秘密已安全保存；列表不会显示其值", resetSecret)
		}
		if update {
			options.UpdateSecret(pageContext, current.View.Revision, secret, done)
		} else {
			options.CreateSecret(pageContext, current.View.Revision, secret, done)
		}
		secret.Value = ""
	}
	deleteRecord := func(kind, id string) {
		current := state()
		var remove func(context.Context, string, string, func(error))
		success := "记录已删除"
		switch kind {
		case "command":
			remove = options.DeleteCommand
			success = "指令已删除"
		case "alias":
			remove = options.DeleteAlias
			success = "别名已删除"
		case "secret":
			remove = options.DeleteSecret
			success = "秘密已删除"
		}
		if remove == nil {
			status.Set("删除功能不可用")
			return
		}
		status.Set("正在删除记录…")
		remove(pageContext, current.View.Revision, id, func(err error) { finish(err, success, nil) })
	}

	inputStyle := core.Style{
		Height: core.Pt(34), Padding: core.Symmetric(0, 10), Background: colors.control,
		BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6, Color: colors.text,
		FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 1},
	}
	field := func(id, label, placeholder string, value func() string, change func(string), maxLength int, masked bool) core.Node {
		return core.View{Style: core.Style{Direction: core.Column, Gap: 4}, Children: []core.Node{
			core.Text{Content: label, Style: core.Style{Color: colors.text, FontSize: 13}},
			core.Input{
				TestID: id, Label: label, Placeholder: placeholder, Value: value, OnChange: change,
				MaxLength: maxLength, Masked: masked,
				Disabled: func() bool { return !state().Ready || state().Busy }, Style: inputStyle,
			},
		}}
	}
	formCard := func(id, title, description string, children ...core.Node) core.Node {
		return core.View{
			TestID: id, Role: core.RoleGroup,
			Style: core.Style{Direction: core.Column, Gap: 10, Padding: core.All(16), Background: colors.card,
				BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8},
			StyleFunc: colors.cardStyle,
			Children: append([]core.Node{
				core.Text{Content: title, Style: core.Style{Color: colors.text, FontSize: 15, FontWeight: core.FontWeightSemibold}},
				core.Text{Content: description, Style: core.Style{Color: colors.subtle, FontSize: 12}},
			}, children...),
		}
	}
	operationDisabled := func() bool { return !state().Ready || state().Busy }
	commandRows := func(view syncdata.View) []core.Node {
		rows := make([]core.Node, 0, len(view.Commands))
		for _, command := range view.Commands {
			item := command
			enabled := item.Enabled
			rows = append(rows, customDataRecordRow(colors, item.Name, item.Trigger, &enabled,
				"app-settings-custom-command-"+item.ID, "command", item.ID,
				pendingDelete, operationDisabled,
				func() {
					pendingDelete.Set("")
					scope.Batch(func() {
						commandID.Set(item.ID)
						commandName.Set(item.Name)
						commandTrigger.Set(item.Trigger)
						commandAction.Set(item.Action)
						commandEnabled.Set(item.Enabled)
						commandEditing.Set(true)
					})
				},
				func() { deleteRecord("command", item.ID) },
			))
		}
		return rows
	}
	aliasRows := func(view syncdata.View) []core.Node {
		rows := make([]core.Node, 0, len(view.Aliases))
		for _, alias := range view.Aliases {
			item := alias
			enabled := item.Enabled
			rows = append(rows, customDataRecordRow(colors, item.Alias, item.Target, &enabled,
				"app-settings-custom-alias-"+item.ID, "alias", item.ID,
				pendingDelete, operationDisabled,
				func() {
					pendingDelete.Set("")
					scope.Batch(func() {
						aliasID.Set(item.ID)
						aliasValue.Set(item.Alias)
						aliasTarget.Set(item.Target)
						aliasEnabled.Set(item.Enabled)
						aliasEditing.Set(true)
					})
				},
				func() { deleteRecord("alias", item.ID) },
			))
		}
		return rows
	}
	secretRows := func(view syncdata.View) []core.Node {
		rows := make([]core.Node, 0, len(view.Secrets))
		for _, secret := range view.Secrets {
			item := secret
			rows = append(rows, customDataRecordRow(colors, item.ID, "类型："+item.Kind, nil,
				"app-settings-custom-secret-"+item.ID, "secret", item.ID,
				pendingDelete, operationDisabled,
				func() {
					pendingDelete.Set("")
					scope.Batch(func() {
						secretID.Set(item.ID)
						secretKind.Set(item.Kind)
						secretValue.Set("")
						secretEditing.Set(true)
					})
				},
				func() { deleteRecord("secret", item.ID) },
			))
		}
		return rows
	}

	commandCard := formCard("app-settings-custom-commands", "自定义指令",
		"维护指令名称、触发词和动作定义；此页面只保存数据，不会执行动作。",
		field("app-settings-custom-command-name", "名称", "例如：打开终端", commandName.Get, commandName.Set, 256, false),
		field("app-settings-custom-command-trigger", "触发词", "例如：term", commandTrigger.Get, commandTrigger.Set, 256, false),
		field("app-settings-custom-command-action", "动作定义", "由后续命令执行器解释", commandAction.Get, commandAction.Set, 2048, false),
		customDataEnabledSwitch("app-settings-custom-command-enabled", "启用此指令", commandEnabled, colors, operationDisabled),
		core.View{Style: core.Style{Direction: core.Row, Gap: 8}, Children: []core.Node{
			base.Button{TestID: "app-settings-custom-command-save", Label: "保存指令", Disabled: operationDisabled,
				Style: pluginSettingsPrimaryButtonStyle(colors), OnPress: func(core.PressEvent) { commandSubmit() },
				Children: []core.Node{core.Text{ContentFunc: func() string {
					if commandEditing.Get() {
						return "保存指令"
					}
					return "添加指令"
				}}}},
			base.Button{TestID: "app-settings-custom-command-reset", Label: "新建指令", Disabled: operationDisabled,
				Style: pluginSettingsSecondaryButtonStyle(colors), OnPress: func(core.PressEvent) { resetCommand() },
				Children: []core.Node{core.Text{Content: "新建"}}},
		}},
		core.Dynamic(func(*core.Scope) core.Node {
			view := state().View
			if len(view.Commands) == 0 {
				return core.Text{Content: "暂无自定义指令", Style: core.Style{Color: colors.subtle, FontSize: 12}}
			}
			return core.View{TestID: "app-settings-custom-command-list", Style: core.Style{Direction: core.Column, Gap: 6}, Children: commandRows(view)}
		}),
	)

	aliasCard := formCard("app-settings-custom-aliases", "搜索别名",
		"支持 NSpark 设置、系统设置和已启用的静态插件入口。目标不可用时别名保留，搜索不会显示该入口。请勿填写本机路径。",
		field("app-settings-custom-alias-value", "别名", "例如：设置", aliasValue.Get, aliasValue.Set, 256, false),
		field("app-settings-custom-alias-target", "目标 ID", "例如：nspark:settings", aliasTarget.Get, aliasTarget.Set, 256, false),
		customDataEnabledSwitch("app-settings-custom-alias-enabled", "启用此别名", aliasEnabled, colors, operationDisabled),
		core.View{Style: core.Style{Direction: core.Row, Gap: 8}, Children: []core.Node{
			base.Button{TestID: "app-settings-custom-alias-save", Label: "保存别名", Disabled: operationDisabled,
				Style: pluginSettingsPrimaryButtonStyle(colors), OnPress: func(core.PressEvent) { aliasSubmit() },
				Children: []core.Node{core.Text{ContentFunc: func() string {
					if aliasEditing.Get() {
						return "保存别名"
					}
					return "添加别名"
				}}}},
			base.Button{TestID: "app-settings-custom-alias-reset", Label: "新建别名", Disabled: operationDisabled,
				Style: pluginSettingsSecondaryButtonStyle(colors), OnPress: func(core.PressEvent) { resetAlias() },
				Children: []core.Node{core.Text{Content: "新建"}}},
		}},
		core.Dynamic(func(*core.Scope) core.Node {
			view := state().View
			if len(view.Aliases) == 0 {
				return core.Text{Content: "暂无搜索别名", Style: core.Style{Color: colors.subtle, FontSize: 12}}
			}
			return core.View{TestID: "app-settings-custom-alias-list", Style: core.Style{Direction: core.Column, Gap: 6}, Children: aliasRows(view)}
		}),
	)

	secretKinds := func() []base.SelectItem {
		return []base.SelectItem{
			{Value: "key", Title: "密钥"}, {Value: "token", Title: "令牌"},
			{Value: "password", Title: "密码"}, {Value: "credential", Title: "凭据"}, {Value: "other", Title: "其他"},
		}
	}
	secretKindSelect := settingsSelect(colors)
	secretKindSelect.TestID = "app-settings-custom-secret-kind"
	secretKindSelect.Label = "秘密类型"
	secretKindSelect.Items = secretKinds
	secretKindSelect.Value = func() *string { value := secretKind.Get(); return &value }
	secretKindSelect.Disabled = operationDisabled
	secretKindSelect.OnChange = func(value *string) {
		if value != nil {
			secretKind.Set(*value)
		}
	}
	secretKindSelect.Trigger = settingsSelectTrigger(colors, "app-settings-custom-secret-kind-value", func() string {
		for _, item := range secretKinds() {
			if item.Value == secretKind.Get() {
				return item.Title
			}
		}
		return "秘密类型"
	})
	secretCard := formCard("app-settings-custom-secrets", "本机秘密",
		"秘密使用本机 AES-GCM Store 保存，并在同步载荷中接受同步口令加密。列表和错误提示不显示秘密值。",
		field("app-settings-custom-secret-value", "秘密值", "输入秘密值；使用后立即从输入状态清除", secretValue.Get, secretValue.Set, 48<<10, true),
		core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 12}, Children: []core.Node{
			core.Text{Content: "秘密类型", Style: core.Style{Color: colors.text, FontSize: 13}}, secretKindSelect,
		}},
		core.Text{ContentFunc: func() string {
			if secretEditing.Get() {
				return "编辑秘密时不会读取旧值；请输入替换值后保存。"
			}
			return "每条秘密使用随机 ID；忘记原值时只能重新输入。"
		}, Style: core.Style{Color: colors.subtle, FontSize: 12}},
		core.View{Style: core.Style{Direction: core.Row, Gap: 8}, Children: []core.Node{
			base.Button{TestID: "app-settings-custom-secret-save", Label: "保存秘密", Disabled: operationDisabled,
				Style: pluginSettingsPrimaryButtonStyle(colors), OnPress: func(core.PressEvent) { secretSubmit() },
				Children: []core.Node{core.Text{ContentFunc: func() string {
					if secretEditing.Get() {
						return "替换秘密值"
					}
					return "添加秘密"
				}}}},
			base.Button{TestID: "app-settings-custom-secret-reset", Label: "新建秘密", Disabled: operationDisabled,
				Style: pluginSettingsSecondaryButtonStyle(colors), OnPress: func(core.PressEvent) { resetSecret() },
				Children: []core.Node{core.Text{Content: "新建"}}},
		}},
		core.Dynamic(func(*core.Scope) core.Node {
			view := state().View
			if len(view.Secrets) == 0 {
				return core.Text{Content: "暂无本机秘密", Style: core.Style{Color: colors.subtle, FontSize: 12}}
			}
			return core.View{TestID: "app-settings-custom-secret-list", Style: core.Style{Direction: core.Column, Gap: 6}, Children: secretRows(view)}
		}),
	)

	return core.View{TestID: "app-settings-custom-data", Style: core.Style{Direction: core.Column, Gap: 16, Padding: core.All(32)}, Children: []core.Node{
		core.Text{Content: "自定义数据", Style: core.Style{Color: colors.text, FontSize: 20, FontWeight: core.FontWeightSemibold}},
		core.Text{Content: "管理自定义指令、搜索别名和本机秘密。数据默认保存在本机；配置同步目标并主动预览、提交后，才会以加密载荷同步。",
			Style: core.Style{Color: colors.subtle, FontSize: 13}},
		core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: []core.Node{
			base.Button{TestID: "app-settings-custom-data-refresh", Label: "刷新本机数据", Disabled: func() bool { return options.Load == nil || state().Busy },
				Style: pluginSettingsSecondaryButtonStyle(colors), OnPress: func(core.PressEvent) { load() },
				Children: []core.Node{core.Text{ContentFunc: func() string {
					if state().Busy {
						return "正在处理…"
					}
					return "刷新"
				}}}},
			core.Dynamic(func(*core.Scope) core.Node {
				current := state()
				if current.Problem == "" {
					return nil
				}
				return core.Text{TestID: "app-settings-custom-data-problem", Role: core.RoleAlert, Content: current.Problem,
					Style: core.Style{Color: colors.danger, FontSize: 12}}
			}),
			core.Text{TestID: "app-settings-custom-data-status", Role: core.RoleStatus, ContentFunc: status.Get,
				Style: core.Style{Color: colors.subtle, FontSize: 12}},
		}},
		core.Show{When: func() bool { return pendingDelete.Get() != "" }, Then: func(*core.Scope) core.Node {
			return core.Text{TestID: "app-settings-custom-data-delete-confirmation", Content: "删除操作不可撤销。请在对应记录行确认删除。",
				Style: core.Style{Color: colors.danger, FontSize: 12}}
		}},
		commandCard,
		aliasCard,
		secretCard,
	}}
}

func customDataEnabledSwitch(
	id, label string,
	value *core.Signal[bool],
	colors settingsTheme,
	disabled func() bool,
) core.Node {
	return settingsEnabledSwitch(id, label, value.Get, value.Set, colors, disabled)
}

func settingsEnabledSwitch(id, label string, checked func() bool, change func(bool), colors settingsTheme, disabled func() bool) core.Node {
	return base.Switch{
		TestID: id, Label: label, Checked: checked, Disabled: disabled, OnChange: change,
		Style: core.Style{FocusVisible: &core.Style{OutlineWidth: 2, OutlineColor: colors.text, OutlineOffset: 2}},
		TrackStyleFunc: func() core.Style {
			if checked() {
				return core.Style{Background: colors.text, BorderColor: colors.text, JustifyContent: core.JustifyEnd}
			}
			current := colors.surfaceColors()
			return core.Style{Background: current.control, BorderColor: current.border}
		},
		TrackStyle: core.Style{
			Width: core.Pt(36), Height: core.Pt(20), Direction: core.Row, AlignItems: core.AlignCenter,
			CornerRadius: 10, Background: colors.control, BorderWidth: 1, BorderColor: colors.border,
			Checked: &core.Style{Background: colors.text, BorderColor: colors.text, JustifyContent: core.JustifyEnd},
		},
		ThumbStyle: core.Style{Width: core.Pt(16), Height: core.Pt(16), CornerRadius: 8,
			Background: colors.subtle, Checked: &core.Style{Background: colors.card}},
	}
}

func customDataRecordRow(
	colors settingsTheme,
	title, detail string,
	enabled *bool,
	id, kind, recordID string,
	pendingDelete *core.Signal[string],
	disabled func() bool,
	edit func(),
	remove func(),
) core.Node {
	detailText := detail
	if enabled != nil {
		state := "已停用"
		if *enabled {
			state = "已启用"
		}
		detailText += " · " + state
	}
	return core.View{TestID: id, Role: core.RoleGroup, Style: core.Style{
		Direction: core.Row, AlignItems: core.AlignCenter, Gap: 10, Padding: core.Symmetric(8, 10),
		Background: colors.control, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6,
	}, Children: []core.Node{
		core.View{Style: core.Style{Direction: core.Column, Gap: 2, FlexGrow: 1}, Children: []core.Node{
			core.Text{Content: title, Style: core.Style{Color: colors.text, FontSize: 13, FontWeight: core.FontWeightSemibold}},
			core.Text{Content: detailText, Style: core.Style{Color: colors.subtle, FontSize: 12}},
		}},
		base.Button{TestID: id + "-edit", Label: "编辑" + title, Style: pluginSettingsSecondaryButtonStyle(colors),
			Disabled: disabled, OnPress: func(core.PressEvent) { edit() }, Children: []core.Node{core.Text{Content: "编辑"}}},
		core.Dynamic(func(*core.Scope) core.Node {
			if pendingDelete.Get() == kind+":"+recordID {
				return core.View{Style: core.Style{Direction: core.Row, Gap: 4}, Children: []core.Node{
					base.Button{TestID: id + "-confirm-delete", Label: "确认删除" + title,
						Style: pluginSettingsDangerButtonStyle(colors), Disabled: disabled, OnPress: func(core.PressEvent) { remove() },
						Children: []core.Node{core.Text{Content: "确认"}}},
					base.Button{TestID: id + "-cancel-delete", Label: "取消删除" + title,
						Style: pluginSettingsSecondaryButtonStyle(colors), Disabled: disabled, OnPress: func(core.PressEvent) { pendingDelete.Set("") },
						Children: []core.Node{core.Text{Content: "取消"}}},
				}}
			}
			return base.Button{TestID: id + "-delete", Label: "删除" + title,
				Style:    pluginSettingsSecondaryButtonStyle(colors),
				Disabled: disabled,
				OnPress:  func(core.PressEvent) { pendingDelete.Set(kind + ":" + recordID) },
				Children: []core.Node{core.Text{Content: "删除"}}}
		}),
	}}
}

func customDataErrorText(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "操作已取消；请刷新并核对本机数据"
	case errors.Is(err, context.DeadlineExceeded):
		return "操作超时；请刷新并核对本机数据"
	case errors.Is(err, syncdata.ErrStoreConflict), errors.Is(err, syncdata.ErrRecordNotFound):
		return "数据已变化或记录不存在，请刷新后重试"
	case errors.Is(err, syncdata.ErrDuplicateID):
		return "记录 ID 已存在，请刷新后重试"
	case errors.Is(err, syncdata.ErrInvalidData), errors.Is(err, syncdata.ErrInvalidSecret):
		return "输入不符合数据格式或长度要求"
	default:
		return "本机数据不可用；未确认本次操作结果，请刷新核对"
	}
}

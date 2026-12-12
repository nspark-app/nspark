package settings

import (
	"errors"
	"os"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

// backupUI 管理本地加密备份的口令、导出与导入交互；不持有文件内容或密钥。
type backupUI struct {
	scope      *core.Scope
	status     *core.Signal[string]
	mode       *core.Signal[string] // ""、"export"、"import"
	passphrase *core.Signal[string]
}

func newBackupUI(scope *core.Scope) *backupUI {
	return &backupUI{
		scope:      scope,
		status:     core.NewSignal(scope, ""),
		mode:       core.NewSignal(scope, ""),
		passphrase: core.NewSignal(scope, ""),
	}
}

// section 绘制“备份与恢复”卡片；口令只在弹层内输入，不写入状态文本。
func (b *backupUI) section(colors settingsTheme) core.Node {
	buttonStyle := func() core.Style {
		current := colors.surfaceColors()
		return core.Style{Background: current.control, BorderColor: current.border}
	}
	return core.View{
		TestID:    "app-settings-backup",
		Role:      core.RoleGroup,
		StyleFunc: colors.cardStyle,
		Style: core.Style{
			Direction: core.Column, Gap: 12, Padding: core.All(16),
			Background: colors.card, BorderWidth: 1, BorderColor: colors.border, CornerRadius: 8,
		},
		Children: []core.Node{
			core.Text{Content: "备份与恢复", Style: core.Style{Color: colors.subtle, FontSize: 13, FontWeight: core.FontWeightSemibold}},
			core.Text{
				Content: "导出主应用设置的口令加密快照；口令不上传、不保存，忘记后无法恢复旧备份。不包含插件数据或密钥。",
				Style:   core.Style{Color: colors.subtle, FontSize: 12},
			},
			core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter, Gap: 8}, Children: []core.Node{
				base.Button{
					TestID: "app-settings-backup-export", Label: "导出加密备份",
					Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: buttonStyle,
					OnPress:  func(core.PressEvent) { b.begin("export") },
					Children: []core.Node{core.Text{Content: "导出备份"}},
				},
				base.Button{
					TestID: "app-settings-backup-import", Label: "导入加密备份",
					Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: buttonStyle,
					OnPress:  func(core.PressEvent) { b.begin("import") },
					Children: []core.Node{core.Text{Content: "导入备份"}},
				},
			}},
			core.Dynamic(func(*core.Scope) core.Node {
				message := b.status.Get()
				if message == "" {
					return nil
				}
				return core.Text{TestID: "app-settings-backup-status", Content: message,
					Style: core.Style{Color: colors.subtle, FontSize: 12}}
			}),
		},
	}
}

// begin 打开口令弹层并清空上一次输入与状态。
func (b *backupUI) begin(mode string) {
	b.passphrase.Set("")
	b.status.Set("")
	b.mode.Set(mode)
}

// dialog 是口令输入弹层；确认后按模式导出或选择文件导入。
func (b *backupUI) dialog(colors settingsTheme) core.Node {
	return base.Dialog{
		Open: func() bool { return b.mode.Get() != "" },
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				b.mode.Set("")
				b.passphrase.Set("")
			}
		},
		TestID:         "app-settings-backup-dialog",
		BackdropTestID: "app-settings-backup-backdrop",
		Role:           core.RoleAlertDialog,
		Label:          "设置备份口令",
		LayerStyle:     core.Style{Direction: core.Row},
		Before: []core.Node{
			core.View{Style: core.Style{Width: core.Pt(SidebarWidth)}},
		},
		PopupStyle: core.Style{
			Direction: core.Column, Width: core.Pct(100), MaxWidth: core.Pt(pluginSettingsDialogWidth),
			Padding: core.All(20), Gap: 12, Background: colors.card,
			BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6,
		},
		PopupStyleFunc: colors.popupStyle,
		Children: []core.Node{
			core.Text{ContentFunc: func() string {
				if b.mode.Get() == "import" {
					return "输入备份口令并选择文件"
				}
				return "设置备份口令"
			}, Style: core.Style{Color: colors.text, FontSize: 16, FontWeight: core.FontWeightSemibold}},
			core.Text{Content: "口令至少 8 个字符，不会上传或保存；丢失后无法恢复备份。",
				Style: core.Style{Color: colors.subtle, FontSize: 12}},
			core.Input{
				TestID: "app-settings-backup-passphrase", Label: "备份口令", Masked: true, AutoFocus: true,
				MaxLength: 256, Value: b.passphrase.Get, OnChange: b.passphrase.Set,
				Style: core.Style{Height: core.Pt(34), Padding: core.Symmetric(0, 10), Background: colors.control,
					BorderWidth: 1, BorderColor: colors.border, CornerRadius: 6, Color: colors.text},
			},
			core.View{Style: core.Style{Direction: core.Row, AlignItems: core.AlignCenter,
				JustifyContent: core.JustifySpaceBetween, Gap: 12}, Children: []core.Node{
				base.Button{
					TestID: "app-settings-backup-cancel", Label: "取消备份",
					Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress:  func(core.PressEvent) { b.mode.Set(""); b.passphrase.Set("") },
					Children: []core.Node{core.Text{Content: "取消"}},
				},
				base.Button{
					TestID: "app-settings-backup-confirm", Label: "确认备份",
					Style: pluginSettingsPrimaryButtonStyle(colors), StyleFunc: colors.controlStyle,
					OnPress:  func(core.PressEvent) { b.confirm() },
					Children: []core.Node{core.Text{Content: "继续"}},
				},
			}},
		},
	}
}

// confirm 校验口令后开始导出或选择导入文件。
func (b *backupUI) confirm() {
	mode := b.mode.Get()
	passphrase := b.passphrase.Get()
	if err := validateBackupPassphrase(passphrase); err != nil {
		b.status.Set("口令至少需要 8 个字符")
		b.mode.Set("")
		return
	}
	b.mode.Set("")
	b.passphrase.Set("")
	if mode == "export" {
		b.export(passphrase)
		return
	}
	b.importFile(passphrase)
}

// export 加密当前设置并交给宿主保存；不在图线程做文件 IO。
func (b *backupUI) export(passphrase string) {
	data, err := EncryptSettingsBackup(b.scope, passphrase)
	if err != nil {
		b.status.Set("生成备份失败，请稍后重试")
		return
	}
	b.scope.SaveFile(core.SaveOptions{
		Name: "nspark-settings-backup.json", MIME: "application/json", Data: data,
	}, func(saved bool, _ string, err error) {
		switch {
		case err != nil:
			b.status.Set("备份保存失败，请稍后重试")
		case saved:
			b.status.Set("加密备份已保存")
		}
	})
}

// importFile 选择备份文件，在后台读取并恢复。
func (b *backupUI) importFile(passphrase string) {
	b.scope.PickFiles(core.PickFilesOptions{
		Multiple: false, Limit: 1, Types: []string{".json"},
		TypesName: "NSpark 设置备份", Title: "导入加密备份", Button: "导入",
	}, func(files []core.File, err error) {
		if err != nil {
			b.status.Set("无法选择备份文件，请稍后重试")
			return
		}
		if len(files) != 1 || files[0].Path == "" {
			return
		}
		path := files[0].Path
		go func() {
			data, readErr := os.ReadFile(path)
			b.scope.Post(func() {
				if b.scope.Disposed() {
					return
				}
				if readErr != nil {
					b.status.Set("读取备份失败，请稍后重试")
					return
				}
				if err := DecryptSettingsBackup(b.scope, passphrase, data); err != nil {
					b.status.Set(backupErrorMessage(err))
					return
				}
				b.status.Set("设置已恢复；快捷键等启动期设置将在重启后生效")
			})
		}()
	})
}

// backupErrorMessage 把备份错误映射为固定中文说明，不携带路径或密文细节。
func backupErrorMessage(err error) string {
	switch {
	case errors.Is(err, ErrBackupPassphrase):
		return "备份口令错误，未修改任何设置"
	case errors.Is(err, ErrBackupPassphraseRequired):
		return "口令至少需要 8 个字符"
	case errors.Is(err, ErrBackupPassphraseTooLong):
		return "口令过长，无法处理此备份"
	case errors.Is(err, ErrBackupFormat), errors.Is(err, ErrBackupValue):
		return "备份文件无效或版本不兼容"
	default:
		return "恢复设置失败，请稍后重试"
	}
}

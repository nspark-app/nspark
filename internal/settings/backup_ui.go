package settings

import (
	"context"
	"errors"
	"maps"
	"sync"

	"github.com/nsgo-dev/nsgo/base"
	"github.com/nsgo-dev/nsgo/core"
)

// backupUI 由设置正文的稳定 Scope 拥有；图线程只捕获/应用设置，后台独占加解密输入。
// 单次操作结束前不接受下一次；离页取消结果交付，销毁时取消并等待后台退出。
type backupUI struct {
	scope      *core.Scope
	ctx        context.Context
	status     *core.Signal[string]
	mode       *core.Signal[string] // ""、"export"、"import"
	passphrase *core.Signal[string]
	busy       *core.Signal[bool]
	request    *backupRequest
	workers    sync.WaitGroup
	encrypt    func(context.Context, string, map[string]string) ([]byte, error)
	decrypt    func(context.Context, string, []byte) (map[string]string, error)
	apply      PreferenceApplier
}

// backupRequest 的上下文只代表一次用户操作；口令仅在文件选择器待答复时暂存。
type backupRequest struct {
	ctx         context.Context
	cancel      context.CancelFunc
	passphrase  string
	preferences *PreferenceState
}

func newBackupUI(scope *core.Scope) *backupUI {
	backup := &backupUI{
		scope:      scope,
		ctx:        scope.Context(),
		status:     core.NewSignal(scope, ""),
		mode:       core.NewSignal(scope, ""),
		passphrase: core.NewSignal(scope, ""),
		busy:       core.NewSignal(scope, false),
		encrypt:    encryptBackupValues,
		decrypt:    decryptBackupValues,
	}
	scope.Cleanup(func() {
		backup.cancel()
		backup.workers.Wait()
	})
	return backup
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
					Disabled: b.busy.Get,
					Style:    pluginSettingsSecondaryButtonStyle(colors), StyleFunc: buttonStyle,
					OnPress:  func(core.PressEvent) { b.begin("export") },
					Children: []core.Node{core.Text{Content: "导出备份"}},
				},
				base.Button{
					TestID: "app-settings-backup-import", Label: "导入加密备份",
					Disabled: b.busy.Get,
					Style:    pluginSettingsSecondaryButtonStyle(colors), StyleFunc: buttonStyle,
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
			core.Dynamic(func(*core.Scope) core.Node {
				if !b.busy.Get() {
					return nil
				}
				return base.Button{
					TestID: "app-settings-backup-stop", Label: "取消当前备份操作",
					Style: pluginSettingsSecondaryButtonStyle(colors), StyleFunc: buttonStyle,
					OnPress: func(core.PressEvent) { b.cancel() }, Children: []core.Node{core.Text{Content: "取消操作"}},
				}
			}),
		},
	}
}

// begin 打开口令弹层并清空上一次输入与状态。
func (backup *backupUI) begin(mode string) {
	if backup.scope.Disposed() || backup.busy.GetUntracked() || backup.mode.GetUntracked() != "" {
		return
	}
	if mode != "export" && mode != "import" {
		return
	}
	backup.passphrase.Set("")
	backup.status.Set("")
	backup.mode.Set(mode)
}

func (backup *backupUI) closePrompt() {
	backup.mode.Set("")
	backup.passphrase.Set("")
}

// cancel 不等待 KDF；其返回前仍保留 busy，防止反复取消叠加内存成本。
// 系统文件对话框由平台关闭；晚到的选择结果仍须检查请求上下文。
func (backup *backupUI) cancel() {
	if backup.request != nil {
		backup.request.cancel()
		backup.request.passphrase = ""
	}
	if backup.scope.Disposed() {
		return
	}
	backup.closePrompt()
	if backup.request != nil {
		backup.status.Set("已请求取消，正在结束备份操作")
	}
}

// dialog 是口令输入弹层；确认后按模式导出或选择文件导入。
func (b *backupUI) dialog(colors settingsTheme) core.Node {
	return base.Dialog{
		Open: func() bool { return b.mode.Get() != "" },
		OnOpenChange: func(open bool, _ base.Reason) {
			if !open {
				b.closePrompt()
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
					OnPress:  func(core.PressEvent) { b.closePrompt() },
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
func (backup *backupUI) confirm() {
	if backup.scope.Disposed() || backup.busy.GetUntracked() {
		return
	}
	mode := backup.mode.GetUntracked()
	if mode != "export" && mode != "import" {
		return
	}
	passphrase := backup.passphrase.GetUntracked()
	backup.closePrompt()
	if err := validateBackupPassphrase(passphrase); err != nil {
		backup.status.Set(backupErrorMessage(err))
		return
	}
	// Scope.Context 跟随当前计算所有者，必须使用构建时捕获的上下文，不能绑定到将关闭的弹层。
	ctx, cancel := context.WithCancel(backup.ctx)
	request := &backupRequest{ctx: ctx, cancel: cancel, passphrase: passphrase}
	backup.request = request
	backup.busy.Set(true)
	if mode == "export" {
		backup.export(request)
		return
	}
	if backup.apply != nil {
		state, err := ReadPreferenceState(backup.scope)
		if err != nil {
			backup.finish(request, backupErrorMessage(err))
			return
		}
		request.preferences = &state
	}
	backup.importFile(request)
}

// finish 仅在图线程释放当前操作，晚到的旧请求不能覆盖新状态。
func (backup *backupUI) finish(request *backupRequest, message string) {
	request.cancel()
	request.passphrase = ""
	if backup.scope.Disposed() || backup.request != request {
		return
	}
	backup.request = nil
	backup.busy.Set(false)
	backup.status.Set(message)
}

func (backup *backupUI) cancelled(request *backupRequest) bool {
	if backup.scope.Disposed() || backup.request != request {
		return true
	}
	if request.ctx.Err() != nil {
		backup.finish(request, "备份操作已取消")
		return true
	}
	return false
}

// export 在图线程捕获快照，在后台加密；保存目标的预检再次拒绝已取消请求。
func (backup *backupUI) export(request *backupRequest) {
	values, err := captureBackupValues(backup.scope)
	if err != nil {
		backup.finish(request, "生成备份失败，请稍后重试")
		return
	}
	passphrase := request.passphrase
	request.passphrase = ""
	encrypt := backup.encrypt
	backup.status.Set("正在生成加密备份…")
	backup.workers.Go(func() {
		data, err := encrypt(request.ctx, passphrase, values)
		backup.scope.Post(func() {
			if backup.cancelled(request) {
				return
			}
			if err != nil {
				backup.finish(request, "生成备份失败，请稍后重试")
				return
			}
			backup.status.Set("请选择备份保存位置")
			backup.scope.SaveFile(core.SaveOptions{
				Name: "nspark-settings-backup.json", MIME: "application/json", Data: data,
				Accept: func(string) error { return request.ctx.Err() },
			}, func(saved bool, _ string, err error) {
				switch {
				case saved:
					backup.finish(request, "加密备份已保存")
				case request.ctx.Err() != nil:
					backup.finish(request, "备份操作已取消")
				case err != nil:
					backup.finish(request, "备份保存失败，请稍后重试")
				default:
					backup.finish(request, "")
				}
			})
		})
	})
}

// importFile 在后台有界读取并解密；完整校验成功且未取消才回图线程恢复。
func (backup *backupUI) importFile(request *backupRequest) {
	backup.status.Set("请选择加密备份文件")
	backup.scope.PickFiles(core.PickFilesOptions{
		Multiple: false, Limit: 1, Types: []string{".json"},
		TypesName: "NSpark 设置备份", Title: "导入加密备份", Button: "导入",
	}, func(files []core.File, err error) {
		if backup.cancelled(request) {
			return
		}
		if err != nil {
			backup.finish(request, "无法选择备份文件，请稍后重试")
			return
		}
		if len(files) != 1 || files[0].Path == "" {
			backup.finish(request, "")
			return
		}
		path := files[0].Path
		passphrase := request.passphrase
		request.passphrase = ""
		decrypt := backup.decrypt
		backup.status.Set("正在读取并解密备份…")
		backup.workers.Go(func() {
			data, readErr := readBackupFile(request.ctx, path)
			var values map[string]string
			var decryptErr error
			if readErr == nil {
				values, decryptErr = decrypt(request.ctx, passphrase, data)
			}
			backup.scope.Post(func() {
				if backup.cancelled(request) {
					return
				}
				if readErr != nil {
					message := "读取备份失败，请稍后重试"
					if errors.Is(readErr, ErrBackupFormat) {
						message = backupErrorMessage(readErr)
					}
					backup.finish(request, message)
					return
				}
				if decryptErr != nil {
					backup.finish(request, backupErrorMessage(decryptErr))
					return
				}
				if backup.apply != nil {
					backup.applyImportedValues(request, values)
					return
				}
				if err := restoreBackupValues(backup.scope, values); err != nil {
					backup.finish(request, backupErrorMessage(err))
					return
				}
				backup.finish(request, "设置已恢复；快捷键等启动期设置将在重启后生效")
			})
		})
	})
}

func (backup *backupUI) applyImportedValues(request *backupRequest, imported map[string]string) {
	if request.preferences == nil {
		backup.finish(request, backupErrorMessage(ErrPreferenceStore))
		return
	}
	values := maps.Clone(request.preferences.Values)
	maps.Copy(values, imported)
	backup.status.Set("正在应用设置并确认呼出快捷键…")
	backup.apply(request.ctx, PreferenceChange{Revision: request.preferences.Revision, Values: values}, func(err error) {
		if err == nil {
			backup.finish(request, "设置已恢复并应用")
			return
		}
		if errors.Is(err, ErrPreferenceUncertain) || errors.Is(err, ErrPreferenceKeyRestore) {
			backup.finish(request, backupErrorMessage(err))
			return
		}
		if backup.cancelled(request) {
			return
		}
		backup.finish(request, backupErrorMessage(err))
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
	case errors.Is(err, ErrPreferenceUncertain):
		return "设置文件提交结果不确定，已停止写入；请重启后核对"
	case errors.Is(err, ErrPreferenceKeyRestore):
		return "恢复未完成，原快捷键未能恢复；请通过托盘打开并核对设置"
	case errors.Is(err, ErrPreferenceConflict):
		return "设置已在导入期间更改，请重新导入"
	case errors.Is(err, ErrPreferenceBusy):
		return "另一项设置应用尚未结束，请稍后重试"
	case errors.Is(err, ErrPreferenceKeyTaken):
		return "备份中的呼出快捷键已被占用，未恢复设置"
	case errors.Is(err, ErrPreferenceKeyTimeout), errors.Is(err, ErrPreferenceKeyUnavailable):
		return "无法确认备份中的呼出快捷键，未恢复设置"
	default:
		return "恢复设置失败，请稍后重试"
	}
}

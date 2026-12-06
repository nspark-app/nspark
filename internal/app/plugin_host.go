package app

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
)

// pluginSettingsOptions 将应用拥有的后台安装路径接到统一主面板中的设置内容。
// Scope.Post 只传深复制的展示快照，Store/Session 从不转交给图线程回调。
func pluginSettingsOptions(ctx context.Context, cx *core.Scope, options installflow.Options,
	log *slog.Logger, showSettings func(),
) (settingsview.Options, func([]string)) {
	state := core.NewSignal(cx, &installflow.State{})
	notice := core.NewSignal(cx, "")
	section := core.NewSignal(cx, settingsview.SectionAppearance)
	installer := installflow.New(ctx, cx.DataDir(), options, func(next installflow.State) {
		snapshot := next.Clone()
		cx.Post(func() {
			// 非阻塞动作和工作完成可能从不同 goroutine 发布，旧结果不覆盖新状态。
			if snapshot.Revision >= state.GetUntracked().Revision {
				state.Set(&snapshot)
			}
		})
	})
	initial := installer.Snapshot()
	state.Set(&initial)
	cx.Cleanup(func() {
		err := installer.Close()
		if err != nil {
			// 退出时只追加一次有界次数的同步清理重试，不重启 worker 或接受新包。
			err = installer.Close()
		}
		if err != nil && log != nil {
			// 底层错误可能包含源包或用户目录，保持本地日志不泄露这些路径。
			log.Error("本地插件安装资源未能完全关闭；未提交暂存可能仍需清理，不能保证重启后自动恢复")
		}
	})

	action := func(fn func() error) {
		err := fn()
		if cx.Disposed() {
			return
		}
		if err != nil {
			notice.Set(installflow.ErrorMessage(err))
			return
		}
		notice.Set("")
	}
	settings := settingsview.Options{
		Section: section,
		Plugins: settingsview.InstallViewOptions{
			State:   func() installflow.State { return state.Get().Clone() },
			Notice:  notice.Get,
			Refresh: func() { action(installer.Refresh) },
			Confirm: func() { action(installer.Confirm) },
			Cancel:  func() { action(installer.Cancel) },
			Touch:   installer.Touch,
		},
	}
	receive := func(paths []string) {
		if len(paths) == 0 || cx.Disposed() {
			return // 选择器取消不打开设置，也不清理现有预览。
		}
		section.Set(settingsview.SectionPlugins)
		if showSettings != nil {
			showSettings()
		}
		filename, err := pluginPackagePath(paths)
		if err != nil {
			notice.Set(installflow.ErrorMessage(err))
			return
		}
		action(func() error { return installer.Prepare(filename) })
	}

	// 选择器持有设置内容的稳定 Scope；面板模式切换后旧答复仍可安全判定。
	var pickerOwner *core.Scope
	settings.Plugins.Import = func(view *core.Scope) {
		if view == nil || view.Disposed() || cx.Disposed() {
			return
		}
		if pickerOwner != nil && !pickerOwner.Disposed() {
			notice.Set(installflow.ErrorMessage(installflow.ErrBusy))
			return
		}
		current := installer.Snapshot()
		if options.OpenStore == nil || current.RecoveryRequired {
			notice.Set(installflow.ErrorMessage(installflow.ErrUnavailable))
			return
		}
		if current.Busy() || current.Preview != nil || current.Phase == installflow.CleanupFailed {
			notice.Set(installflow.ErrorMessage(installflow.ErrBusy))
			return
		}

		pickerOwner = view
		view.PickFiles(core.PickFilesOptions{
			Multiple: false, Limit: 1, Types: []string{install.Extension},
			TypesName: "NSpark 插件包", Title: "导入本地插件", Button: "预览",
		}, func(files []core.File, err error) {
			if pickerOwner != view {
				return
			}
			pickerOwner = nil
			if view.Disposed() || cx.Disposed() {
				return
			}
			if err != nil {
				notice.Set("无法选择插件包，请稍后重试")
				return
			}
			if len(files) == 0 {
				return
			}
			if len(files) != 1 {
				notice.Set(installflow.ErrorMessage(installflow.ErrManyFiles))
				return
			}
			if files[0].Temporary || files[0].Path == "" {
				notice.Set(installflow.ErrorMessage(installflow.ErrFile))
				return
			}
			receive([]string{files[0].Path})
		})
	}

	return settings, receive
}

// pluginPackagePath 只筛选交付形态，不在图线程访问磁盘或打开用户文件。
// 实际普通文件、链接、格式和兼容性检查由后台 Store.Prepare 统一执行。
func pluginPackagePath(paths []string) (string, error) {
	if len(paths) != 1 {
		return "", installflow.ErrManyFiles
	}
	filename := paths[0]
	if filename == "" || !filepath.IsAbs(filename) ||
		!strings.EqualFold(filepath.Ext(filename), install.Extension) {
		return "", installflow.ErrFile
	}

	return filename, nil
}

package app

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/installflow"
	"github.com/nspark-dev/nspark/internal/search"
	settingsview "github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/telemetry"
)

// pluginSettingsOptions 将应用拥有的后台安装路径接到统一主面板中的设置内容。
// Scope.Post 只传深复制的展示快照，Store/Session 从不转交给图线程回调。
// 返回的安装器只用于宿主侧只读读取已启用版本；运行入口仍由应用组合层持有。
func pluginSettingsOptions(ctx context.Context, cx *core.Scope, options installflow.Options,
	log *slog.Logger, showSettings func(), publishSearch func(*search.Index),
	openPlugin func(string) error, closePlugin func(string),
	telemetryRecords ...func(telemetry.Event),
) (settingsview.Options, func([]string), func(), *installflow.Installer, *marketSession) {
	state := core.NewSignal(cx, &installflow.State{})
	notice := core.NewSignal(cx, "")
	section := core.NewSignal(cx, settingsview.SectionAppearance)
	publishSnapshot := pluginSnapshotPublisher(state, publishSearch)
	var recordTelemetry func(telemetry.Event)
	if len(telemetryRecords) > 0 {
		recordTelemetry = telemetryRecords[0]
	}
	pluginChangeTracker := &pluginTelemetryTracker{recordTelemetry: recordTelemetry}
	var pendingGrants pluginGrantUpdate
	pendingUninstallCleanup := newPluginUninstallCleanup()
	installer := installflow.New(ctx, cx.DataDir(), options, func(next installflow.State) {
		snapshot := next.Clone()
		candidate := pluginSearchIndex(snapshot)
		cx.Post(func() {
			if snapshot.Revision > state.GetUntracked().Revision {
				if err := pendingGrants.finish(cx, snapshot); err != nil {
					notice.Set("插件已安装，但权限保存失败，请在插件详情中核对授权")
					snapshot.Error = true
				}
			}
			pluginChangeTracker.Apply(snapshot)
			publishSnapshot(snapshot, candidate)
		})
	})
	initial := installer.Snapshot()
	pluginChangeTracker.Seed(initial)
	publishSnapshot(initial, pluginSearchIndex(initial))

	// 卸载勾选“同时删除数据”时，等记录确认从快照移除后再清 NSGo 存储分区，
	// 避免卸载失败却先丢数据。清理失败保留待处理标记，后续刷新或状态更新会重试。
	cx.Run(func() {
		cx.Effect(func() {
			snapshot := state.Get()
			if snapshot == nil {
				return
			}
			attempted, failed := pendingUninstallCleanup.retry(*snapshot,
				func(id string) error { return clearPluginStorage(cx, id) },
				func(id string) error { return settingsview.ResetPluginGrants(cx, id) },
			)
			if !attempted {
				return
			}
			if failed {
				notice.Set(pluginMessageUninstallCleanupFailed)
				return
			}
			if notice.GetUntracked() == pluginMessageUninstallCleanupFailed {
				notice.Set("")
			}
		})
	})
	market := newMarketSession(ctx, cx, "", "", installer.PrepareExpected, notice)
	market.prepareSource = installer.PrepareExpectedFromSource
	// NSGo 逆序执行清理。先停止下载，再关闭安装器，最后由市场会话删除源包。
	cx.Cleanup(func() {
		market.stop()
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
		Market:  market.options(),
		Plugins: settingsview.InstallViewOptions{
			State:   func() installflow.State { return state.Get().Clone() },
			Notice:  notice.Get,
			Refresh: func() { action(installer.Refresh) },
			Confirm: func(revision uint64) {
				current := installer.Snapshot()
				if current.Revision != revision || current.Phase != installflow.Previewing || current.Preview == nil {
					notice.Set(installflow.MessageNoPreview)
					return
				}
				preview := current.Preview
				var previous []string
				if preview.Current != nil {
					previous = preview.Current.Manifest.Capabilities
				}
				if err := settingsview.ReconcilePluginGrants(cx, preview.Manifest.ID, previous, previous); err != nil {
					notice.Set("无法核对原有权限，已停止安装，请检查权限存储后重试")
					return
				}
				action(func() error {
					if err := installer.ConfirmPreview(revision); err != nil {
						return err
					}
					pendingGrants = pluginGrantUpdate{revision: revision, preview: preview}
					return nil
				})
			},
			Cancel: func() { action(installer.Cancel) },
			Touch:  installer.Touch,
			LoadIcon: func(ctx context.Context, expected catalog.Record, _ core.ResourceInfo) (string, error) {
				return installer.LoadInstalledIcon(ctx, expected)
			},
			SetEnabled: func(expected catalog.Record, enabled bool) {
				// 状态动作使用专属固定原因，底层路径和安装错误文本不交给界面。
				err := installer.SetEnabled(expected.Clone(), enabled)
				if cx.Disposed() {
					return
				}
				notice.Set(installflow.EnabledErrorMessage(err))
			},
			Open: func(expected catalog.Record) {
				// 运行器在设置内容之后创建；失败只显示固定提示，不展示路径或脚本原文。
				if openPlugin == nil {
					return
				}
				if err := openPlugin(expected.Manifest.ID); err != nil && !cx.Disposed() {
					notice.Set(pluginMessageOpenFailed)
				}
			},
			Uninstall: func(expected catalog.Record, deleteData bool) {
				// 只在安装器确认可受理后关闭会话，避免被拒绝的请求无故结束插件；
				// 回调先于 worker 读取文件，保证移除已安装目录前会话已结束。
				err := installer.UninstallWithData(expected.Clone(), deleteData, func() {
					if closePlugin != nil {
						closePlugin(expected.Manifest.ID)
					}
				})
				if err == nil {
					// 受理后登记待清理项；未勾选时撤销此前的持久化数据清理标记。
					// 卸载会移除安装记录，授权名单随后复位，重新安装回到默认确认。
					pendingUninstallCleanup.schedule(expected.Manifest.ID, deleteData)
				}
				if cx.Disposed() {
					return
				}
				notice.Set(installflow.UninstallErrorMessage(err))
			},
			ClearData: func(expected catalog.Record) {
				// 先结束该插件的运行会话，再清除 NSGo 存储分区与遗留文件目录；
				// 清除不卸载安装文件，也不改变启用状态。
				var storageErr error
				err := installer.ClearData(expected.Clone(), func() {
					if closePlugin != nil {
						closePlugin(expected.Manifest.ID)
					}
					storageErr = clearPluginStorage(cx, expected.Manifest.ID)
				})
				if cx.Disposed() {
					return
				}
				if storageErr != nil {
					notice.Set(installflow.MessageDataClearFailed)
					return
				}
				notice.Set(installflow.DataClearErrorMessage(err))
			},
			CapabilityGrants: func(expected catalog.Record) settingsview.PluginPermissions {
				return settingsview.ReadPluginPermissions(cx, expected.Manifest.ID, expected.Manifest.Capabilities)
			},
			SetCapabilityGrant: func(expected catalog.Record, capability string, granted bool) {
				current := installer.Snapshot()
				if current.RecoveryRequired || (current.Phase != installflow.Idle && current.Phase != installflow.Complete) ||
					!slices.ContainsFunc(current.Records, func(record catalog.Record) bool { return reflect.DeepEqual(record, expected) }) {
					notice.Set("插件状态已变化，请重新打开详情核对权限")
					return
				}
				if err := settingsview.SetPluginGrant(cx, expected.Manifest.ID, expected.Manifest.Capabilities, capability, granted); err != nil {
					notice.Set("权限设置保存失败，请稍后重试")
					return
				}
				// 旧实例是否需要重启由授权卡片按实际持有的权限展示。
				notice.Set("权限设置已保存")
			},
		},
	}
	receiveIn := func(paths []string, activate func()) {
		if len(paths) == 0 || cx.Disposed() {
			return // 选择器取消不打开设置，也不清理现有预览。
		}
		if activate != nil {
			activate()
		} else {
			section.Set(settingsview.SectionPlugins)
			if showSettings != nil {
				showSettings()
			}
		}
		filename, err := pluginPackagePath(paths)
		if err != nil {
			notice.Set(installflow.ErrorMessage(err))
			return
		}
		action(func() error { return installer.Prepare(filename) })
	}
	// 启动及运行期间的文件交付仍走主面板；选择器可以指定当前设置实例。
	receive := func(paths []string) { receiveIn(paths, nil) }
	startupRefresh := func() {
		if options.OpenStore == nil || cx.Disposed() {
			return
		}
		// NSGo 0.5.0 将注册前缓存的文件通过 Post 交付；刷新必须排在同一队列后面。
		cx.Post(func() {
			err := installer.Refresh()
			if err == nil || errors.Is(err, installflow.ErrBusy) {
				return // 首批文件已经占用安装器时，只跳过自动刷新，不丢弃或重试文件。
			}
			// 自动刷新不清除或覆盖文件交付产生的输入错误。
			if notice.GetUntracked() == "" {
				notice.Set(installflow.ErrorMessage(err))
			}
		})
	}

	// 拖放和选择器共用安装器状态检查，避免在选择器等待期间抢占预览。
	var pickerOwner *core.Scope
	canImport := func(view *core.Scope) bool {
		if view == nil || view.Disposed() || cx.Disposed() {
			return false
		}
		if pickerOwner != nil && !pickerOwner.Disposed() {
			notice.Set(installflow.ErrorMessage(installflow.ErrBusy))
			return false
		}
		current := installer.Snapshot()
		if options.OpenStore == nil || current.RecoveryRequired || current.Phase == installflow.Unavailable || current.Phase == installflow.Closed {
			notice.Set(installflow.ErrorMessage(installflow.ErrUnavailable))
			return false
		}
		if current.Busy() || current.Preview != nil || current.Phase == installflow.CleanupFailed {
			notice.Set(installflow.ErrorMessage(installflow.ErrBusy))
			return false
		}
		return true
	}
	settings.Plugins.Drop = func(view *core.Scope, uris []string, activate func()) {
		if len(uris) == 0 || !canImport(view) {
			return
		}
		if len(uris) != 1 {
			notice.Set(installflow.MessageManyFiles)
			return
		}
		filename, err := droppedPluginPath(uris[0])
		if err != nil {
			notice.Set(installflow.ErrorMessage(err))
			return
		}
		receiveIn([]string{filename}, activate)
	}
	// 选择器持有设置内容的稳定 Scope；面板模式切换后旧答复仍可安全判定。
	settings.Plugins.Import = func(view *core.Scope, activate func()) {
		if !canImport(view) {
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
			receiveIn([]string{files[0].Path}, activate)
		})
	}

	return settings, receive, startupRefresh, installer, market
}

// pluginGrantUpdate 仅在图线程保存已受理的确认，目录摘要和普通刷新均不能授予能力。
type pluginGrantUpdate struct {
	revision uint64
	preview  *install.Preview
}

func (update *pluginGrantUpdate) finish(cx *core.Scope, state installflow.State) error {
	preview := update.preview
	if preview == nil || state.Revision <= update.revision || state.Phase == installflow.Committing {
		return nil
	}
	update.preview = nil
	if state.Phase != installflow.Complete {
		return nil
	}
	var previous []string
	if preview.Current != nil {
		previous = preview.Current.Manifest.Capabilities
	}
	for _, record := range state.Records {
		if record.TransactionID == "" || (preview.Current != nil && record.TransactionID == preview.Current.TransactionID) ||
			record.Source != preview.Source || !reflect.DeepEqual(record.Manifest, preview.Manifest) {
			continue
		}
		return settingsview.ReconcilePluginGrants(cx, record.Manifest.ID, previous, record.Manifest.Capabilities)
	}
	return install.ErrTransactionConflict
}

// pluginTelemetryTracker 以安装器 Revision 维护变化基线，迟到快照不能重复触发统计。
// 它只在应用图线程调用；记录副本与安装器状态隔离，避免异步回调共享可变数据。
type pluginTelemetryTracker struct {
	revision        uint64
	records         []catalog.Record
	recordTelemetry func(telemetry.Event)
}

// Seed 设置安装器初始化快照；初始化快照不产生安装或更新事件。
func (tracker *pluginTelemetryTracker) Seed(snapshot installflow.State) {
	if tracker == nil {
		return
	}
	tracker.revision = snapshot.Revision
	tracker.records = cloneCatalogRecords(snapshot.Records)
}

// Apply 接收单调状态快照，仅在提交完成时比较安装记录变化。
func (tracker *pluginTelemetryTracker) Apply(snapshot installflow.State) {
	if tracker == nil || snapshot.Revision <= tracker.revision {
		return
	}

	previous := tracker.records
	tracker.revision = snapshot.Revision
	if snapshot.Phase == installflow.Complete && tracker.recordTelemetry != nil {
		previousByID := make(map[string]catalog.Record, len(previous))
		for _, record := range previous {
			previousByID[record.Manifest.ID] = record
		}
		for _, record := range snapshot.Records {
			previousRecord, ok := previousByID[record.Manifest.ID]
			if !ok {
				tracker.recordTelemetry(telemetry.Event{
					Type:          telemetry.EventInstall,
					PluginID:      record.Manifest.ID,
					PluginVersion: record.Manifest.Version,
				})
				continue
			}
			if previousRecord.Manifest.Version != record.Manifest.Version {
				tracker.recordTelemetry(telemetry.Event{
					Type:          telemetry.EventUpdate,
					PluginID:      record.Manifest.ID,
					PluginVersion: record.Manifest.Version,
				})
			}
		}
	}
	tracker.records = cloneCatalogRecords(snapshot.Records)
}

// cloneCatalogRecords 深复制记录，避免变化检测持有安装器快照的可变切片。
func cloneCatalogRecords(records []catalog.Record) []catalog.Record {
	cloned := make([]catalog.Record, len(records))
	for index, record := range records {
		cloned[index] = record.Clone()
	}
	return cloned
}

// pluginSnapshotPublisher 只在图线程消费独立快照，展示状态与有效搜索各自单调前进。
// 更新的忙碌/失败快照没有候选索引，不能吞掉较晚抵达的已确认搜索更新。
func pluginSnapshotPublisher(state *core.Signal[*installflow.State], publishSearch func(*search.Index),
) func(installflow.State, *search.Index) {
	var searchRevision uint64

	return func(snapshot installflow.State, candidate *search.Index) {
		if snapshot.Revision >= state.GetUntracked().Revision {
			state.Set(&snapshot)
		}
		if candidate != nil && publishSearch != nil && snapshot.Revision >= searchRevision {
			searchRevision = snapshot.Revision
			publishSearch(candidate)
		}
	}
}

// droppedPluginPath 只解码本机文件 URL。core.FileFromURL 会同步访问磁盘，
// 此处留给安装器后台检查文件本身，避免阻塞窗口的事件处理。
func droppedPluginPath(raw string) (string, error) {
	uri, err := url.Parse(raw)
	if err != nil || uri.Scheme != "file" || uri.User != nil || uri.Opaque != "" ||
		(uri.Host != "" && !strings.EqualFold(uri.Host, "localhost")) ||
		uri.RawQuery != "" || uri.ForceQuery || uri.Fragment != "" ||
		!strings.HasPrefix(uri.Path, "/") || strings.HasPrefix(uri.Path, "//") || strings.ContainsAny(uri.Path, "\\\x00") {
		return "", installflow.ErrFile
	}
	path := uri.Path
	if filepath.VolumeName(path[1:]) != "" {
		path = path[1:]
	}
	return filepath.FromSlash(path), nil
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

const pluginMessageUninstallCleanupFailed = "插件已卸载，但数据或权限清理未完成，请点击刷新后重试"

// pluginUninstallCleanup 保存卸载提交后仍需完成的宿主侧清理。
//
// 它只在应用图线程访问；失败项保留在集合中，避免一次瞬时存储错误被
// 当成成功吞掉。插件记录仍由安装器独立维护，清理失败不会恢复已卸载插件。
type pluginUninstallCleanup struct {
	data   map[string]struct{}
	grants map[string]struct{}
}

func newPluginUninstallCleanup() *pluginUninstallCleanup {
	return &pluginUninstallCleanup{
		data:   make(map[string]struct{}),
		grants: make(map[string]struct{}),
	}
}

// schedule 登记一次已受理卸载的后续清理动作。
func (cleanup *pluginUninstallCleanup) schedule(id string, deleteData bool) {
	if cleanup == nil || id == "" {
		return
	}
	if deleteData {
		cleanup.data[id] = struct{}{}
	} else {
		delete(cleanup.data, id)
	}
	cleanup.grants[id] = struct{}{}
}

// retry 只处理已从安装快照移除的插件；失败项留待下一次状态更新重试。
func (cleanup *pluginUninstallCleanup) retry(state installflow.State,
	clearData func(string) error, resetGrants func(string) error,
) (attempted, failed bool) {
	if cleanup == nil {
		return false, false
	}
	for id := range cleanup.data {
		if stateHasRecord(state, id) {
			continue
		}
		attempted = true
		if clearData == nil || clearData(id) != nil {
			failed = true
			continue
		}
		delete(cleanup.data, id)
	}
	for id := range cleanup.grants {
		if stateHasRecord(state, id) {
			continue
		}
		attempted = true
		if resetGrants == nil || resetGrants(id) != nil {
			failed = true
			continue
		}
		delete(cleanup.grants, id)
	}

	return attempted, failed
}

// stateHasRecord 报告快照中是否仍存在指定插件。
func stateHasRecord(state installflow.State, id string) bool {
	for _, record := range state.Records {
		if record.Manifest.ID == id {
			return true
		}
	}
	return false
}

// clearPluginStorage 在图线程清空该插件 ID 的 NSGo 存储分区。
//
// 使用独立子 Scope 的 ProvideStorage 定位分区，不触碰其他插件或宿主数据；
// 调用方必须已确认该分区可以删除（例如用户显式清除或卸载已提交）。
func clearPluginStorage(cx *core.Scope, id string) error {
	if cx == nil || cx.Disposed() || id == "" {
		return nil
	}
	var clearErr error
	cx.Run(func() {
		part := cx.Child()
		part.Run(func() {
			part.ProvideStorage(id, 0)
			storage := part.Storage()
			storage.Clear()
			clearErr = storage.Err()
		})
		part.Dispose()
	})
	return clearErr
}

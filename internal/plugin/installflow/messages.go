package installflow

import (
	"context"
	"errors"
	"io/fs"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// 供设置窗展示的固定中文原因。
//
// 这些文本只描述用户可理解的类别，不包含源包路径、安装根、用户名或底层
// 错误串；底层错误只用于 errors.Is/As 分类，不直接回显。
const (
	MessageUnavailable          = "本地插件安装暂不可用"
	MessageInstallConfig        = "本地插件安装依赖或策略未配置完成"
	MessageInstallPlatform      = "当前系统不支持本地插件安装"
	MessageInstallDirectory     = "插件安装目录无效或无法访问"
	MessageInstallLocked        = "插件安装目录正被其他实例占用"
	MessageInstallClosed        = "本地插件安装会话已关闭"
	MessageInstallRecovery      = "插件安装目录恢复失败，已停止导入"
	MessageInstallMetadata      = "插件安装记录或事务日志无效，已停止导入"
	MessageFileAccess           = "无法访问插件包或安装文件，请检查文件是否存在及读写权限"
	MessageBusy                 = "请先完成或取消当前安装操作"
	MessageNoPreview            = "当前没有可确认的安装预览"
	MessageManyFiles            = "一次只能导入一个插件包"
	MessageFile                 = "请选择一个本地 .nspp 插件包"
	MessageIdentityMismatch     = "插件包与目录条目的 ID 或版本不一致，已拒绝安装"
	MessageCanceled             = "安装操作已取消"
	MessageTimeout              = "安装操作超时，请重试"
	MessageConflict             = "插件在预览后已发生变化，请重新预览并确认"
	MessageVersionExists        = "该插件版本已安装，未覆盖现有版本"
	MessageMigrationRequired    = "插件数据 schema 已变化，但未声明可用的迁移入口"
	MessageMigrationUnavailable = "插件数据迁移无法执行，已保留当前版本和数据"
	MessageCleanup              = "安装暂存清理失败，请重试取消"
	MessageCommitted            = "插件安装登记已完成"
	MessageCommittedFinalize    = "安装登记已提交，但收尾失败，请重启后检查"
	MessageUncertain            = "安装状态不确定，需要重启后恢复"
	MessageCompatibility        = "插件包与当前宿主版本不兼容"
	MessageInvalidPackage       = "插件包格式或内容无效"
	MessagePreviewTimeout       = "预览已超时，安装已取消"
	MessageFailure              = "插件安装失败"
)

// 启用状态使用独立用语，避免把状态登记误报为安装、授权或运行。
const (
	MessageEnabled              = "插件已启用，未授予能力或运行插件"
	MessageDisabled             = "插件已禁用"
	MessageEnabledChanging      = "正在更改插件启用状态"
	MessageEnabledBusy          = "请先完成或取消当前插件操作"
	MessageEnabledUnavailable   = "插件启用状态暂不可更改"
	MessageEnabledClosed        = "插件管理已关闭，无法更改启用状态"
	MessageEnabledCanceled      = "启用状态更改已取消"
	MessageEnabledTimeout       = "启用状态更改超时，请重试"
	MessageEnabledConflict      = "插件记录已发生变化，请刷新后重试"
	MessageEnabledCompatibility = "插件与当前宿主版本或支持能力不兼容"
	MessageEnabledDamaged       = "插件文件或入口已损坏，无法更改启用状态"
	MessageEnabledFinalize      = "插件启用状态已更改，但收尾失败，请重启后检查"
	MessageEnabledUncertain     = "插件启用状态尚未确认，请重启后检查"
	MessageEnabledRecovery      = "插件状态需要恢复，请重启后再更改启用状态"
	MessageEnabledFailure       = "插件启用状态更改失败"
)

// 清除插件数据与卸载分开，保留安装文件与授权记录。
const (
	MessageDataClearing          = "正在清除插件数据"
	MessageDataCleared           = "插件数据已清除"
	MessageDataClearCanceled     = "清除插件数据已取消"
	MessageDataClearConflict     = "插件记录已发生变化，请刷新后重试"
	MessageDataClearFailed       = "插件数据清除失败"
	MessageDataClearLegacyFailed = "当前数据已清除，但旧版数据未清除，请重试"
	MessageDataClearUnavailable  = "清除插件数据暂不可用"
	MessageDataClearBusy         = "请先完成或取消当前插件操作"
	MessageDataClearClosed       = "插件管理已关闭，无法清除数据"
	MessageDataClearRecovery     = "插件状态需要恢复，请重启后再清除数据"
)

// DataClearErrorMessage 将清除数据错误映射为不包含底层路径的固定中文说明。
func DataClearErrorMessage(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return MessageDataClearCanceled
	case errors.Is(err, ErrBusy):
		return MessageDataClearBusy
	case errors.Is(err, ErrUnavailable):
		return MessageDataClearUnavailable
	case errors.Is(err, install.ErrStoreClosed):
		return MessageDataClearClosed
	case errors.Is(err, install.ErrNeedsRecovery):
		return MessageDataClearRecovery
	case errors.Is(err, install.ErrTransactionConflict):
		return MessageDataClearConflict
	default:
		return MessageDataClearFailed
	}
}

// 卸载使用独立用语，明确文件移除与插件数据保留，不把卸载误报为禁用。
const (
	MessageUninstalling               = "正在卸载插件"
	MessageUninstalled                = "插件已卸载，插件数据已保留"
	MessageUninstalledDataCleared     = "插件已卸载，插件数据已删除"
	MessageUninstallDataFailed        = "插件已卸载，但插件数据未完全删除，请刷新后重试"
	MessageUninstallTempFailed        = "插件已卸载，但临时数据清理失败，请刷新后重试"
	MessageUninstallHostCleanupFailed = "插件已卸载，但旧数据或权限清理未完成，请刷新后重试"
	MessageUninstallFinalize          = "插件已卸载，但残留文件清理失败，请重启后检查"
	MessageUninstallMoreMissing       = "插件已卸载，仍有插件缺少文件，恢复后将继续清理"
	MessageUninstallCanceled          = "卸载已取消"
	MessageUninstallTimeout           = "卸载超时，请重试"
	MessageUninstallBusy              = "请先完成或取消当前插件操作"
	MessageUninstallConflict          = "插件记录已发生变化，请刷新后重试"
	MessageUninstallUnavailable       = "插件卸载暂不可用"
	MessageUninstallClosed            = "插件管理已关闭，无法卸载"
	MessageUninstallDamaged           = "插件安装记录或文件形态异常，无法卸载"
	MessageUninstallUncertain         = "卸载状态尚未确认，请重启后检查"
	MessageUninstallRecovery          = "插件状态需要恢复，请重启后再卸载"
	MessageUninstallFailure           = "插件卸载失败"
)

// UninstallErrorMessage 将卸载错误映射为不包含底层路径的固定中文说明。
func UninstallErrorMessage(err error) string {
	if err == nil {
		return ""
	}

	message, _, _ := uninstallFailureState(err)

	return message
}

// uninstallFailureState 优先确认提交点，再区分不确定、待恢复与普通失败。
// 已提交错误不能被底层取消覆盖；不确定或待恢复错误必须阻断后续写入。
func uninstallFailureState(err error) (message string, isError, blocked bool) {
	if commitErr, ok := errors.AsType[*install.CommitError](err); ok && commitErr != nil {
		if commitErr.Committed {
			return MessageUninstallFinalize, true, true
		}
		if commitErr.State == install.CommitUncertain {
			return MessageUninstallUncertain, true, true
		}
	}

	switch {
	case errors.Is(err, install.ErrUncertainCommit):
		return MessageUninstallUncertain, true, true
	case errors.Is(err, install.ErrNeedsRecovery), errors.Is(err, install.ErrRecovery):
		return MessageUninstallRecovery, true, true
	case errors.Is(err, install.ErrStoreClosed):
		return MessageUninstallClosed, true, false
	case errors.Is(err, context.DeadlineExceeded):
		return MessageUninstallTimeout, true, false
	case errors.Is(err, context.Canceled):
		return MessageUninstallCanceled, false, false
	case errors.Is(err, ErrBusy):
		return MessageUninstallBusy, false, false
	case errors.Is(err, install.ErrTransactionConflict),
		errors.Is(err, install.ErrManifestMismatch),
		errors.Is(err, install.ErrPluginNotInstalled):
		return MessageUninstallConflict, true, false
	case errors.Is(err, ErrUnavailable),
		errors.Is(err, install.ErrUnsupportedPlatform),
		errors.Is(err, install.ErrInvalidRoot),
		errors.Is(err, install.ErrStoreLocked),
		errors.Is(err, install.ErrInvalidPolicy):
		return MessageUninstallUnavailable, true, false
	case errors.Is(err, catalog.ErrInvalidRecord),
		errors.Is(err, install.ErrInvalidMetadata),
		errors.Is(err, install.ErrUnsafeMetadata),
		errors.Is(err, install.ErrMetadataLimit):
		return MessageUninstallDamaged, true, false
	default:
		return MessageUninstallFailure, true, false
	}
}

// EnabledErrorMessage 将启用状态错误映射为不包含底层路径的固定中文说明。
func EnabledErrorMessage(err error) string {
	if err == nil {
		return ""
	}

	message, _, _ := enabledFailureState(err)

	return message
}

// enabledFailureState 优先确认发布点，再区分不确定、待恢复与普通失败。
// 已发布错误不能被底层取消覆盖；不确定或待恢复错误必须阻断后续写入。
func enabledFailureState(err error) (message string, isError, blocked bool) {
	if commitErr, ok := errors.AsType[*install.CommitError](err); ok && commitErr != nil {
		if commitErr.Committed {
			return MessageEnabledFinalize, true, true
		}
		if commitErr.State == install.CommitUncertain {
			return MessageEnabledUncertain, true, true
		}
	}

	switch {
	case errors.Is(err, install.ErrUncertainCommit):
		return MessageEnabledUncertain, true, true
	case errors.Is(err, install.ErrNeedsRecovery), errors.Is(err, install.ErrRecovery):
		return MessageEnabledRecovery, true, true
	case errors.Is(err, install.ErrStoreClosed):
		return MessageEnabledClosed, true, false
	case errors.Is(err, context.DeadlineExceeded):
		return MessageEnabledTimeout, true, false
	case errors.Is(err, context.Canceled):
		return MessageEnabledCanceled, false, false
	case errors.Is(err, ErrBusy):
		return MessageEnabledBusy, false, false
	case errors.Is(err, install.ErrTransactionConflict),
		errors.Is(err, install.ErrManifestMismatch),
		errors.Is(err, install.ErrPluginNotInstalled):
		return MessageEnabledConflict, true, false
	case pluginInstallIsCompatibilityError(err):
		return MessageEnabledCompatibility, true, false
	case errors.Is(err, ErrUnavailable),
		errors.Is(err, install.ErrUnsupportedPlatform),
		errors.Is(err, install.ErrInvalidRoot),
		errors.Is(err, install.ErrStoreLocked),
		errors.Is(err, install.ErrInvalidPolicy):
		return MessageEnabledUnavailable, true, false
	case errors.Is(err, catalog.ErrInvalidRecord),
		errors.Is(err, install.ErrInvalidMetadata),
		errors.Is(err, install.ErrUnsafeMetadata),
		errors.Is(err, install.ErrMetadataLimit),
		errors.Is(err, install.ErrBundleTooLarge),
		pluginInstallIsInvalidPackageError(err):
		return MessageEnabledDamaged, true, false
	default:
		return MessageEnabledFailure, true, false
	}
}

// ErrorMessage 把底层错误映射为固定中文原因。
//
// 调用方可以安全地把返回值直接显示给用户；函数不拼接底层错误文本，也不
// 返回路径。nil 返回空字符串，表示没有需要展示的错误。
func ErrorMessage(err error) string {
	if err == nil {
		return ""
	}

	_, message, _, _ := failureState(err)

	return message
}

// failureState 分类失败并给出展示阶段、固定原因、是否错误与恢复要求。
//
// 分类顺序有语义：已提交优先于其它原因；不确定/需要恢复必须提示重启；
// 清理失败不能被普通的取消文本掩盖；只有无法归类的错误才使用通用失败文本。
func failureState(err error) (Phase, string, bool, bool) {
	if err == nil {
		return Idle, MessageFailure, true, false
	}

	var commitErr *install.CommitError
	if errors.As(err, &commitErr) {
		if commitErr.Committed {
			return Complete, MessageCommittedFinalize, true, true
		}
		if commitErr.State == install.CommitUncertain {
			return Unavailable, MessageUncertain, true, true
		}
	}

	switch {
	case errors.Is(err, install.ErrUncertainCommit),
		errors.Is(err, install.ErrNeedsRecovery):
		return Unavailable, MessageUncertain, true, true
	case errors.Is(err, install.ErrRecovery):
		// 安装根恢复失败优先于内部原因，不能伪装成可重试的预览冲突。
		return Unavailable, MessageInstallRecovery, true, false
	case errors.Is(err, install.ErrCleanup):
		return Idle, MessageCleanup, true, false
	case errors.Is(err, context.DeadlineExceeded):
		return Idle, MessageTimeout, true, false
	case errors.Is(err, context.Canceled):
		return Idle, MessageCanceled, false, false
	case errors.Is(err, install.ErrVersionExists):
		return Idle, MessageVersionExists, true, false
	case errors.Is(err, manifest.ErrMigrationRequired):
		return Idle, MessageMigrationRequired, true, false
	case errors.Is(err, install.ErrDataMigrationUnavailable):
		return Idle, MessageMigrationUnavailable, true, false
	case errors.Is(err, manifest.ErrMigrationDowngrade):
		return Idle, MessageMigrationRequired, true, false
	case errors.Is(err, install.ErrTransactionConflict),
		errors.Is(err, install.ErrManifestMismatch):
		return Idle, MessageConflict, true, false
	case errors.Is(err, ErrBusy):
		return Idle, MessageBusy, false, false
	case errors.Is(err, ErrIdentityMismatch):
		return Idle, MessageIdentityMismatch, true, false
	case errors.Is(err, ErrNoPreview):
		return Idle, MessageNoPreview, false, false
	case errors.Is(err, ErrManyFiles):
		return Idle, MessageManyFiles, false, false
	case errors.Is(err, ErrFile):
		return Idle, MessageFile, false, false
	case errors.Is(err, install.ErrStoreLocked):
		return Unavailable, MessageInstallLocked, true, false
	case errors.Is(err, install.ErrUnsupportedPlatform):
		return Unavailable, MessageInstallPlatform, true, false
	case errors.Is(err, install.ErrStoreClosed):
		return Unavailable, MessageInstallClosed, true, false
	case errors.Is(err, install.ErrInvalidRoot),
		errors.Is(err, errInvalidPluginDataDir),
		errors.Is(err, install.ErrInvalidStagingParent):
		return Unavailable, MessageInstallDirectory, true, false
	case errors.Is(err, install.ErrInvalidMetadata),
		errors.Is(err, install.ErrUnsafeMetadata),
		errors.Is(err, install.ErrMetadataLimit),
		errors.Is(err, install.ErrInvalidJournal):
		return Unavailable, MessageInstallMetadata, true, false
	case errors.Is(err, install.ErrInvalidPolicy), errors.Is(err, install.ErrNilStore):
		return Unavailable, MessageInstallConfig, true, false
	case errors.Is(err, ErrUnavailable):
		// 该哨兵也用于拒绝后续动作，不能据此推断初始失败属于配置还是恢复。
		return Unavailable, MessageUnavailable, true, false
	case pluginInstallIsCompatibilityError(err):
		return Idle, MessageCompatibility, true, false
	case pluginInstallIsInvalidPackageError(err):
		return Idle, MessageInvalidPackage, true, false
	case errors.Is(err, fs.ErrPermission), errors.Is(err, fs.ErrNotExist):
		// 未带安装根哨兵的 I/O 错误也可能来自源包，不能误报为安装记录损坏。
		return Idle, MessageFileAccess, true, false
	default:
		return Idle, MessageFailure, true, false
	}
}

// pluginInstallIsCompatibilityError 识别宿主版本或能力不匹配。
func pluginInstallIsCompatibilityError(err error) bool {
	if errors.Is(err, manifest.ErrIncompatibleHostAPI) ||
		errors.Is(err, manifest.ErrIncompatibleNSGo) ||
		errors.Is(err, manifest.ErrUnsupportedCapability) {
		return true
	}

	var installErr *install.Error

	return errors.As(err, &installErr) && installErr.Stage == install.StageCompatibility
}

// pluginInstallIsInvalidPackageError 识别格式、归档和清单内容错误。
func pluginInstallIsInvalidPackageError(err error) bool {
	for _, sentinel := range []error{
		// 归档预检与安全解包。
		archive.ErrInvalidLimits,
		archive.ErrInvalidArchive,
		archive.ErrLimitExceeded,
		archive.ErrCorruptArchive,
		archive.ErrUnsupportedArchive,
		archive.ErrEntryExists,
		archive.ErrInvalidPath,
		archive.ErrUnsafeMode,
		archive.ErrDuplicatePath,
		archive.ErrPathTypeConflict,
		// 清单结构与语义。
		manifest.ErrInvalidManifest,
		manifest.ErrUnsupportedFormat,
		manifest.ErrUnsupportedFormatVersion,
		manifest.ErrUnsupportedTarget,
		manifest.ErrInvalidID,
		manifest.ErrInvalidVersion,
		manifest.ErrInvalidPath,
		// 包准备入口与资源检查。
		install.ErrInvalidExtension,
		install.ErrNotRegularFile,
		install.ErrMissingManifest,
		install.ErrManifestTooLarge,
		install.ErrMissingEntry,
		install.ErrInvalidEntry,
		install.ErrMissingIcon,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}

	return false
}

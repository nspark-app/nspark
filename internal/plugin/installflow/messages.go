package installflow

import (
	"context"
	"errors"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// 供设置窗展示的固定中文原因。
//
// 这些文本只描述用户可理解的类别，不包含源包路径、安装根、用户名或底层
// 错误串；底层错误只用于 errors.Is/As 分类，不直接回显。
const (
	MessageUnavailable       = "本地插件安装暂不可用"
	MessageBusy              = "请先完成或取消当前安装操作"
	MessageNoPreview         = "当前没有可确认的安装预览"
	MessageManyFiles         = "一次只能导入一个插件包"
	MessageFile              = "请选择一个本地 .nspark 插件包"
	MessageCanceled          = "安装操作已取消"
	MessageTimeout           = "安装操作超时，请重试"
	MessageConflict          = "插件在预览后已发生变化，请重新预览并确认"
	MessageVersionExists     = "该插件版本已安装，未覆盖现有版本"
	MessageCleanup           = "安装暂存清理失败，请重试取消"
	MessageCommitted         = "插件安装登记已完成，但未授权或运行插件"
	MessageCommittedFinalize = "安装登记已提交，但收尾失败，请重启后检查"
	MessageUncertain         = "安装状态不确定，需要重启后恢复"
	MessageCompatibility     = "插件包与当前宿主版本不兼容"
	MessageInvalidPackage    = "插件包格式或内容无效"
	MessagePreviewTimeout    = "预览已超时，安装已取消"
	MessageFailure           = "插件安装失败"
)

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
	case errors.Is(err, install.ErrCleanup):
		return Idle, MessageCleanup, true, false
	case errors.Is(err, context.DeadlineExceeded):
		return Idle, MessageTimeout, true, false
	case errors.Is(err, context.Canceled):
		return Idle, MessageCanceled, false, false
	case errors.Is(err, install.ErrVersionExists):
		return Idle, MessageVersionExists, true, false
	case errors.Is(err, install.ErrTransactionConflict),
		errors.Is(err, install.ErrManifestMismatch):
		return Idle, MessageConflict, true, false
	case errors.Is(err, ErrBusy):
		return Idle, MessageBusy, false, false
	case errors.Is(err, ErrNoPreview):
		return Idle, MessageNoPreview, false, false
	case errors.Is(err, ErrManyFiles):
		return Idle, MessageManyFiles, false, false
	case errors.Is(err, ErrFile):
		return Idle, MessageFile, false, false
	case errors.Is(err, ErrUnavailable),
		errors.Is(err, install.ErrUnsupportedPlatform),
		errors.Is(err, install.ErrInvalidRoot),
		errors.Is(err, install.ErrStoreLocked),
		errors.Is(err, install.ErrStoreClosed),
		errors.Is(err, install.ErrRecovery),
		errors.Is(err, install.ErrInvalidMetadata),
		errors.Is(err, install.ErrUnsafeMetadata),
		errors.Is(err, install.ErrMetadataLimit),
		errors.Is(err, install.ErrInvalidJournal),
		errors.Is(err, install.ErrInvalidPolicy),
		errors.Is(err, install.ErrInvalidStagingParent),
		errors.Is(err, install.ErrNilStore):
		return Unavailable, MessageUnavailable, true, false
	case pluginInstallIsCompatibilityError(err):
		return Idle, MessageCompatibility, true, false
	case pluginInstallIsInvalidPackageError(err):
		return Idle, MessageInvalidPackage, true, false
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

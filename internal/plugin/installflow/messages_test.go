package installflow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// TestPluginInstallErrorMessageFixedReasons 固定用户可见原因的映射。
func TestPluginInstallErrorMessageFixedReasons(t *testing.T) {
	t.Parallel()

	injectedPath := `C:\Users\someone\secret.nspp`
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "nil", err: nil, want: ""},
		{name: "canceled", err: fmt.Errorf("wrap: %w", context.Canceled), want: MessageCanceled},
		{name: "timeout", err: fmt.Errorf("wrap: %w", context.DeadlineExceeded), want: MessageTimeout},
		{
			name: "compatibility host api",
			err:  &install.Error{Stage: install.StageCompatibility, Err: manifest.ErrIncompatibleHostAPI},
			want: MessageCompatibility,
		},
		{name: "compatibility nsgo", err: manifest.ErrIncompatibleNSGo, want: MessageCompatibility},
		{name: "compatibility capability", err: manifest.ErrUnsupportedCapability, want: MessageCompatibility},
		{
			name: "transaction conflict",
			err:  fmt.Errorf("%w: %s", install.ErrTransactionConflict, injectedPath),
			want: MessageConflict,
		},
		{name: "manifest changed", err: install.ErrManifestMismatch, want: MessageConflict},
		{name: "version exists", err: install.ErrVersionExists, want: MessageVersionExists},
		{name: "migration required", err: manifest.ErrMigrationRequired, want: MessageMigrationRequired},
		{name: "migration unavailable", err: install.ErrDataMigrationUnavailable, want: MessageMigrationUnavailable},
		{name: "migration downgrade", err: manifest.ErrMigrationDowngrade, want: MessageMigrationRequired},
		{
			name: "committed with error",
			err: &install.CommitError{
				State:     install.CommitPublished,
				Committed: true,
				Err:       errors.New(injectedPath),
			},
			want: MessageCommittedFinalize,
		},
		{
			name: "uncertain commit",
			err:  fmt.Errorf("%w: %s", install.ErrUncertainCommit, injectedPath),
			want: MessageUncertain,
		},
		{
			name: "uncertain commit error",
			err: &install.CommitError{
				State: install.CommitUncertain,
				Err:   errors.New(injectedPath),
			},
			want: MessageUncertain,
		},
		{name: "needs recovery", err: install.ErrNeedsRecovery, want: MessageUncertain},
		{name: "cleanup", err: fmt.Errorf("%w: %s", install.ErrCleanup, injectedPath), want: MessageCleanup},
		{name: "invalid root", err: fmt.Errorf("%w: %s", install.ErrInvalidRoot, injectedPath), want: MessageInstallDirectory},
		{name: "invalid data directory", err: fmt.Errorf("%w: %s", errInvalidPluginDataDir, injectedPath), want: MessageInstallDirectory},
		{name: "invalid staging directory", err: install.ErrInvalidStagingParent, want: MessageInstallDirectory},
		{name: "locked", err: install.ErrStoreLocked, want: MessageInstallLocked},
		{name: "closed", err: install.ErrStoreClosed, want: MessageInstallClosed},
		{name: "unsupported platform", err: install.ErrUnsupportedPlatform, want: MessageInstallPlatform},
		{name: "invalid policy", err: install.ErrInvalidPolicy, want: MessageInstallConfig},
		{name: "missing store", err: install.ErrNilStore, want: MessageInstallConfig},
		{name: "invalid metadata", err: install.ErrInvalidMetadata, want: MessageInstallMetadata},
		{name: "unsafe metadata", err: install.ErrUnsafeMetadata, want: MessageInstallMetadata},
		{name: "metadata limit", err: install.ErrMetadataLimit, want: MessageInstallMetadata},
		{name: "invalid journal", err: install.ErrInvalidJournal, want: MessageInstallMetadata},
		{name: "root permission", err: fmt.Errorf("%w: %w", install.ErrInvalidRoot, fs.ErrPermission), want: MessageInstallDirectory},
		{name: "permission without root context", err: &fs.PathError{Op: "open", Path: injectedPath, Err: fs.ErrPermission}, want: MessageFileAccess},
		{name: "missing source", err: &install.Error{Stage: install.StageInput, Err: fs.ErrNotExist}, want: MessageFileAccess},
		{name: "unavailable unspecified", err: ErrUnavailable, want: MessageUnavailable},
		{name: "busy", err: ErrBusy, want: MessageBusy},
		{name: "no preview", err: ErrNoPreview, want: MessageNoPreview},
		{name: "many files", err: ErrManyFiles, want: MessageManyFiles},
		{name: "file", err: ErrFile, want: MessageFile},
		{name: "corrupt archive", err: archive.ErrCorruptArchive, want: MessageInvalidPackage},
		{name: "invalid manifest", err: manifest.ErrInvalidID, want: MessageInvalidPackage},
		{name: "invalid extension", err: install.ErrInvalidExtension, want: MessageInvalidPackage},
		{
			name: "unknown underlying path",
			err:  errors.New("install: open " + injectedPath),
			want: MessageFailure,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := ErrorMessage(tc.err)
			if got != tc.want {
				t.Fatalf("ErrorMessage() = %q, want %q", got, tc.want)
			}
			if strings.Contains(got, `C:\`) || strings.Contains(got, "secret") {
				t.Fatalf("message %q leaked underlying path", got)
			}
		})
	}
}

func TestMigrationUnavailableMessageDescribesExecutionFailure(t *testing.T) {
	if strings.Contains(MessageMigrationUnavailable, "尚未接入") {
		t.Fatalf("迁移失败文案仍声称功能未接入：%q", MessageMigrationUnavailable)
	}
	if got := ErrorMessage(install.ErrDataMigrationUnavailable); got != MessageMigrationUnavailable {
		t.Fatalf("迁移不可用文案 = %q，期望 %q", got, MessageMigrationUnavailable)
	}
}

// TestPluginInstallFailureStateUnavailableCategories 保持各不可用原因的阶段和写入合同。
// 未带根哨兵的文件访问错误仍可重试，不能伪装成安装根恢复失败。
func TestPluginInstallFailureStateUnavailableCategories(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		phase   Phase
		message string
	}{
		{name: "root", err: install.ErrInvalidRoot, phase: Unavailable, message: MessageInstallDirectory},
		{name: "data directory", err: errInvalidPluginDataDir, phase: Unavailable, message: MessageInstallDirectory},
		{name: "staging", err: install.ErrInvalidStagingParent, phase: Unavailable, message: MessageInstallDirectory},
		{name: "locked", err: install.ErrStoreLocked, phase: Unavailable, message: MessageInstallLocked},
		{name: "platform", err: install.ErrUnsupportedPlatform, phase: Unavailable, message: MessageInstallPlatform},
		{name: "closed", err: install.ErrStoreClosed, phase: Unavailable, message: MessageInstallClosed},
		{name: "policy", err: install.ErrInvalidPolicy, phase: Unavailable, message: MessageInstallConfig},
		{name: "missing store", err: install.ErrNilStore, phase: Unavailable, message: MessageInstallConfig},
		{name: "metadata", err: install.ErrInvalidMetadata, phase: Unavailable, message: MessageInstallMetadata},
		{name: "unsafe metadata", err: install.ErrUnsafeMetadata, phase: Unavailable, message: MessageInstallMetadata},
		{name: "metadata limit", err: install.ErrMetadataLimit, phase: Unavailable, message: MessageInstallMetadata},
		{name: "journal", err: install.ErrInvalidJournal, phase: Unavailable, message: MessageInstallMetadata},
		{name: "unspecified unavailable", err: ErrUnavailable, phase: Unavailable, message: MessageUnavailable},
		{name: "source permission", err: &install.Error{Stage: install.StageInput, Err: fs.ErrPermission}, phase: Idle, message: MessageFileAccess},
		{name: "source disappeared", err: &install.Error{Stage: install.StageInput, Err: fs.ErrNotExist}, phase: Idle, message: MessageFileAccess},
		{name: "recovery permission", err: errors.Join(install.ErrRecovery, fs.ErrPermission), phase: Unavailable, message: MessageInstallRecovery},
		{name: "metadata permission", err: errors.Join(install.ErrInvalidMetadata, fs.ErrPermission), phase: Unavailable, message: MessageInstallMetadata},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := fmt.Errorf(`D:\private\plugins: %w`, tc.err)
			phase, message, isError, blocked := failureState(err)
			if phase != tc.phase || message != tc.message || !isError || blocked {
				t.Fatalf("failureState() = %q/%q/error %v/blocked %v, want %q/%q/true/false", phase, message, isError, blocked, tc.phase, tc.message)
			}
		})
	}
}

// TestPluginEnabledErrorMessageFixedReasons 只允许展示状态专属分类，不回显路径或安装用语。
func TestPluginEnabledErrorMessageFixedReasons(t *testing.T) {
	t.Parallel()

	privatePath := `D:\private\plugins\current.json`
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{name: "nil"},
		{name: "busy", err: ErrBusy, want: MessageEnabledBusy},
		{name: "unavailable", err: ErrUnavailable, want: MessageEnabledUnavailable},
		{name: "closed", err: install.ErrStoreClosed, want: MessageEnabledClosed},
		{name: "cancel", err: context.Canceled, want: MessageEnabledCanceled},
		{name: "deadline", err: context.DeadlineExceeded, want: MessageEnabledTimeout},
		{name: "conflict", err: install.ErrTransactionConflict, want: MessageEnabledConflict},
		{name: "manifest changed", err: install.ErrManifestMismatch, want: MessageEnabledConflict},
		{name: "missing record", err: install.ErrPluginNotInstalled, want: MessageEnabledConflict},
		{name: "host api", err: manifest.ErrIncompatibleHostAPI, want: MessageEnabledCompatibility},
		{name: "nsgo", err: manifest.ErrIncompatibleNSGo, want: MessageEnabledCompatibility},
		{name: "capability", err: manifest.ErrUnsupportedCapability, want: MessageEnabledCompatibility},
		{name: "missing entry", err: install.ErrMissingEntry, want: MessageEnabledDamaged},
		{name: "invalid entry", err: install.ErrInvalidEntry, want: MessageEnabledDamaged},
		{name: "oversized entry", err: install.ErrBundleTooLarge, want: MessageEnabledDamaged},
		{name: "invalid manifest", err: manifest.ErrInvalidManifest, want: MessageEnabledDamaged},
		{name: "unsafe metadata", err: install.ErrUnsafeMetadata, want: MessageEnabledDamaged},
		{name: "uncertain", err: install.ErrUncertainCommit, want: MessageEnabledUncertain},
		{name: "needs recovery", err: install.ErrNeedsRecovery, want: MessageEnabledRecovery},
		{name: "recovery error", err: install.ErrRecovery, want: MessageEnabledRecovery},
		{
			name: "published beats canceled and uncertain", want: MessageEnabledFinalize,
			err: &install.CommitError{
				State: install.CommitPublished, Committed: true,
				Err: errors.Join(context.Canceled, install.ErrUncertainCommit),
			},
		},
		{
			name: "uncertain beats canceled", want: MessageEnabledUncertain,
			err: &install.CommitError{State: install.CommitUncertain, Err: context.Canceled},
		},
		{
			name: "not published cleanup needs recovery", want: MessageEnabledRecovery,
			err: &install.CommitError{
				State: install.CommitNotCommitted, Err: errors.Join(install.ErrNeedsRecovery, context.Canceled),
			},
		},
		{name: "not published", err: &install.CommitError{State: install.CommitNotCommitted}, want: MessageEnabledFailure},
		{name: "unknown path", err: errors.New(privatePath), want: MessageEnabledFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.err
			if err != nil {
				err = fmt.Errorf("%s: %w", privatePath, err)
			}
			got := EnabledErrorMessage(err)
			if got != tc.want || strings.Contains(got, "private") || strings.Contains(got, `D:\`) ||
				strings.Contains(got, "安装") {
				t.Fatalf("EnabledErrorMessage() = %q, want fixed state reason %q", got, tc.want)
			}
		})
	}
}

// TestPluginInstallFailureStateCommittedKeepsSuccess 确认已提交错误保留成功语义。
func TestPluginInstallFailureStateCommittedKeepsSuccess(t *testing.T) {
	t.Parallel()

	err := &install.CommitError{
		State:     install.CommitPublished,
		Committed: true,
		Err:       fmt.Errorf("remove journal: %w", install.ErrUncertainCommit),
	}
	phase, message, isError, blocked := failureState(err)
	if phase != Complete || message != MessageCommittedFinalize || !isError || !blocked {
		t.Fatalf("failure state = %q, %q, %v, %v; want complete/finalize/error/blocked",
			phase, message, isError, blocked)
	}
}

// TestPluginInstallFailureStateUncertainBlocksWrites 确认不确定结果要求恢复。
func TestPluginInstallFailureStateUncertainBlocksWrites(t *testing.T) {
	t.Parallel()

	phase, message, isError, blocked := failureState(
		fmt.Errorf("%w: %w", install.ErrUncertainCommit, errors.New(`D:\data`)))
	if phase != Unavailable || message != MessageUncertain || !isError || !blocked {
		t.Fatalf("failure state = %q, %q, %v, %v; want unavailable/uncertain/error/blocked",
			phase, message, isError, blocked)
	}
}

// TestPluginInstallFailureStateRecoveryPrecedence 固定包装及 Join 后的分类优先级。
// 恢复失败不能伪装成可重试的预览冲突，但已提交和不确定结果仍拥有更高优先级。
func TestPluginInstallFailureStateRecoveryPrecedence(t *testing.T) {
	t.Parallel()

	privatePath := `D:\private\plugins\current.json`
	cases := []struct {
		name    string
		err     error
		phase   Phase
		message string
		blocked bool
	}{
		{
			name: "recovery", err: install.ErrRecovery,
			phase: Unavailable, message: MessageInstallRecovery,
		},
		{
			name: "manifest conflict remains retryable", err: install.ErrManifestMismatch,
			phase: Idle, message: MessageConflict,
		},
		{
			name: "transaction conflict remains retryable", err: install.ErrTransactionConflict,
			phase: Idle, message: MessageConflict,
		},
		{
			name:  "recovery wraps manifest conflict",
			err:   fmt.Errorf("%w: installed version: %w", install.ErrRecovery, install.ErrManifestMismatch),
			phase: Unavailable, message: MessageInstallRecovery,
		},
		{
			name:  "recovery joins manifest conflict",
			err:   errors.Join(install.ErrRecovery, install.ErrManifestMismatch),
			phase: Unavailable, message: MessageInstallRecovery,
		},
		{
			name:  "recovery follows transaction conflict",
			err:   errors.Join(install.ErrTransactionConflict, install.ErrRecovery),
			phase: Unavailable, message: MessageInstallRecovery,
		},
		{
			name: "recovery beats cleanup", err: errors.Join(install.ErrCleanup, install.ErrRecovery),
			phase: Unavailable, message: MessageInstallRecovery,
		},
		{
			name: "recovery beats cancellation", err: errors.Join(context.Canceled, install.ErrRecovery),
			phase: Unavailable, message: MessageInstallRecovery,
		},
		{
			name:  "uncertain beats recovery",
			err:   errors.Join(install.ErrRecovery, install.ErrUncertainCommit, install.ErrManifestMismatch),
			phase: Unavailable, message: MessageUncertain, blocked: true,
		},
		{
			name:  "needs recovery beats recovery failure",
			err:   errors.Join(install.ErrRecovery, install.ErrNeedsRecovery, install.ErrTransactionConflict),
			phase: Unavailable, message: MessageUncertain, blocked: true,
		},
		{
			name: "published beats recovery",
			err: &install.CommitError{
				State: install.CommitPublished, Committed: true,
				Err: errors.Join(install.ErrRecovery, install.ErrManifestMismatch, context.Canceled),
			},
			phase: Complete, message: MessageCommittedFinalize, blocked: true,
		},
		{
			name: "uncertain commit error beats recovery",
			err: &install.CommitError{
				State: install.CommitUncertain,
				Err:   errors.Join(install.ErrRecovery, install.ErrTransactionConflict),
			},
			phase: Unavailable, message: MessageUncertain, blocked: true,
		},
		{
			name: "uncommitted recovery failure stays unavailable",
			err: &install.CommitError{
				State: install.CommitNotCommitted,
				Err:   errors.Join(install.ErrRecovery, install.ErrManifestMismatch),
			},
			phase: Unavailable, message: MessageInstallRecovery,
		},
	}
	wrappers := []struct {
		name string
		wrap func(error) error
	}{
		{name: "direct", wrap: func(err error) error { return err }},
		{name: "wrapped", wrap: func(err error) error { return fmt.Errorf("%s: %w", privatePath, err) }},
		{name: "joined", wrap: func(err error) error { return errors.Join(errors.New(privatePath), err) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, wrapper := range wrappers {
				t.Run(wrapper.name, func(t *testing.T) {
					err := wrapper.wrap(tc.err)
					phase, message, isError, blocked := failureState(err)
					if phase != tc.phase || message != tc.message {
						t.Fatalf("failure state = %q, %q; want %q, %q", phase, message, tc.phase, tc.message)
					}
					if !isError || blocked != tc.blocked {
						t.Fatalf("failure flags = error %v, blocked %v; want true, %v", isError, blocked, tc.blocked)
					}
					if got := ErrorMessage(err); got != tc.message || strings.Contains(got, "private") {
						t.Fatalf("ErrorMessage() = %q, want fixed reason %q", got, tc.message)
					}
				})
			}
		})
	}
}

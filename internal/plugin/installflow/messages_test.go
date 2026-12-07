package installflow

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/archive"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

// TestPluginInstallErrorMessageFixedReasons 固定用户可见原因的映射。
func TestPluginInstallErrorMessageFixedReasons(t *testing.T) {
	t.Parallel()

	injectedPath := `C:\Users\someone\secret.nspark`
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
		{name: "unavailable root", err: fmt.Errorf("%w: %s", install.ErrInvalidRoot, injectedPath), want: MessageUnavailable},
		{name: "unavailable config", err: ErrUnavailable, want: MessageUnavailable},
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
			phase: Unavailable, message: MessageUnavailable,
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
			phase: Unavailable, message: MessageUnavailable,
		},
		{
			name:  "recovery joins manifest conflict",
			err:   errors.Join(install.ErrRecovery, install.ErrManifestMismatch),
			phase: Unavailable, message: MessageUnavailable,
		},
		{
			name:  "recovery follows transaction conflict",
			err:   errors.Join(install.ErrTransactionConflict, install.ErrRecovery),
			phase: Unavailable, message: MessageUnavailable,
		},
		{
			name: "recovery beats cleanup", err: errors.Join(install.ErrCleanup, install.ErrRecovery),
			phase: Unavailable, message: MessageUnavailable,
		},
		{
			name: "recovery beats cancellation", err: errors.Join(context.Canceled, install.ErrRecovery),
			phase: Unavailable, message: MessageUnavailable,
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
			phase: Unavailable, message: MessageUnavailable,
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

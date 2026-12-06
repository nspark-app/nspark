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

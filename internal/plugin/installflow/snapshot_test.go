package installflow

import (
	"context"
	"errors"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/catalog"
)

func TestSnapshotLeaseBlocksInstallationChanges(t *testing.T) {
	requireWindows(t)
	installer, _ := newTestInstaller(t, t.Context(), t.TempDir(), testOptions())
	if err := installer.Refresh(); err != nil {
		t.Fatal(err)
	}
	waitForState(t, installer, "安装根初始化", func(state State) bool {
		return state.Revision > 0 && state.Phase == Idle
	})
	lease, err := installer.AcquireSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if records := lease.Records(); records == nil {
		t.Fatal("snapshot lease returned nil records for an initialized empty store")
	}
	if err := installer.Refresh(); !errors.Is(err, ErrBusy) {
		t.Fatalf("Refresh() while leased = %v, want ErrBusy", err)
	}
	if err := installer.SetEnabled(catalog.Record{}, true); !errors.Is(err, ErrBusy) {
		t.Fatalf("SetEnabled() while leased = %v, want ErrBusy", err)
	}
	if err := installer.Uninstall(catalog.Record{}, nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("Uninstall() while leased = %v, want ErrBusy", err)
	}
	if err := installer.ClearData(catalog.Record{}, nil); !errors.Is(err, ErrBusy) {
		t.Fatalf("ClearData() while leased = %v, want ErrBusy", err)
	}
	lease.Close()
	if err := installer.Refresh(); err != nil {
		t.Fatalf("Refresh() after lease release = %v", err)
	}
}

func TestSnapshotLeaseSetEnabledAndWaitConfirmsRevision(t *testing.T) {
	installer, _, record := newEnabledInstaller(t)
	lease, err := installer.AcquireSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()

	if err := lease.SetEnabledAndWait(t.Context(), record, false); err != nil {
		t.Fatal(err)
	}
	state := installer.Snapshot()
	if state.Busy() || len(state.Records) != 1 || state.Records[0].Enabled {
		t.Fatalf("SetEnabledAndWait() returned before publishing disabled state: %+v", state)
	}

	revision := state.Revision
	if err := lease.SetEnabledAndWait(t.Context(), state.Records[0], false); err != nil {
		t.Fatal(err)
	}
	if current := installer.Snapshot(); current.Revision != revision {
		t.Fatal("same-value request was queued instead of recognized as already confirmed")
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := lease.SetEnabledAndWait(canceled, state.Records[0], true); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled request = %v", err)
	}
	if current := installer.Snapshot(); current.Revision != revision {
		t.Fatal("pre-canceled request changed installer state")
	}
}

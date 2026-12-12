package installflow

import (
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

//go:build windows && integration

package syncflow_test

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/desktop"

	"github.com/nspark-dev/nspark/internal/settings"
	"github.com/nspark-dev/nspark/internal/syncflow"
	"github.com/nspark-dev/nspark/internal/syncinventory"
	"github.com/nspark-dev/nspark/internal/syncjournal"
	"github.com/nspark-dev/nspark/internal/syncmerge"
)

func TestAppliedConfigurationPersistsPreferencesBeforePairedBaseline(test *testing.T) {
	remote := &memoryRemote{}
	client, codec := pairedClient(test, remote)
	seed := pairedCandidate(test, client, newJournal(test))
	dataDirectory := test.TempDir()
	preferenceDirectory := filepath.Join(dataDirectory, "preferences")
	if err := os.Mkdir(preferenceDirectory, 0o700); err != nil {
		test.Fatal(err)
	}
	preferences, err := settings.OpenPreferenceStore(test.Context(), preferenceDirectory)
	if err != nil {
		test.Fatal(err)
	}
	defer preferences.Close()
	local, err := preferences.Replace(test.Context(), "", nil)
	if err != nil {
		test.Fatal(err)
	}
	preferenceCodec, err := settings.NewSyncPreferencesCodec()
	if err != nil {
		test.Fatal(err)
	}
	snapshot, err := preferenceCodec.Snapshot(local.Values)
	if err != nil {
		test.Fatal(err)
	}
	journalDirectory := test.TempDir()
	journal, err := syncjournal.Open(journalDirectory, appliedProfile)
	if err != nil {
		test.Fatal(err)
	}
	defer journal.Close()
	plan, err := client.PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
		Enabled: true, Local: snapshot,
	}, journal)
	if err != nil {
		test.Fatal(err)
	}
	defer plan.Discard()
	result, err := plan.Commit(test.Context(), []byte(testPassphrase), nil)
	if err != nil || !reflect.DeepEqual(result.Snapshot, seed.Snapshot) {
		test.Fatalf("receiving remote configuration = %v", err)
	}
	beforeApply, err := journal.Load(test.Context())
	if err != nil || beforeApply.Baseline != nil || beforeApply.Checkpoint != nil || beforeApply.Pending == nil {
		test.Fatal("remote commit advanced baseline before local application")
	}
	values, err := codec.Values(result.Snapshot)
	if err != nil {
		test.Fatal(err)
	}
	appliedPreferences, err := preferences.Replace(test.Context(), local.Revision, values)
	if err != nil || !maps.Equal(appliedPreferences.Values, values) {
		test.Fatalf("local preference commit = %v", err)
	}
	completed, err := client.CompleteApplied(test.Context(), []byte(testPassphrase), syncflow.CompleteAppliedRequest{
		Enabled: true, Journal: journal, ExpectedRevision: result.RecoveryRevision,
		Checkpoint: pairedCheckpoint(test, codec, result.Snapshot),
	})
	if err != nil {
		test.Fatal(err)
	}
	if err := preferences.Close(); err != nil {
		test.Fatal(err)
	}
	if err := journal.Close(); err != nil {
		test.Fatal(err)
	}
	reopenedJournal, err := syncjournal.Open(journalDirectory, appliedProfile)
	if err != nil {
		test.Fatal(err)
	}
	defer reopenedJournal.Close()
	restored, err := client.ReadApplied(test.Context(), []byte(testPassphrase), syncflow.AppliedRequest{Enabled: true, Journal: reopenedJournal})
	if err != nil || !reflect.DeepEqual(restored, completed) {
		test.Fatal("restart lost paired applied metadata")
	}
	checkpoint, err := syncinventory.DecodeCheckpoint(restored.Checkpoint)
	if err != nil {
		test.Fatal(err)
	}
	root := core.NewRoot(core.RootOptions{DataDir: dataDirectory})
	defer root.Dispose()
	var captured syncmerge.Snapshot
	root.Run(func() {
		if err := settings.BindLocalPreferences(root); err != nil {
			test.Fatal(err)
		}
		if err := settings.SaveWindowMaterial(root, desktop.WindowMaterialMica); err != nil {
			test.Fatal(err)
		}
		captured, err = settings.CaptureSyncConfiguration(root, nil, restored.Baseline.Snapshot, checkpoint)
	})
	if err != nil || captured["plugin:dev.example.remote"].Tombstone {
		test.Fatal("restart capture misreported remote-only plugin as uninstall")
	}
	values, err = codec.Values(captured)
	if err != nil || !maps.Equal(values, map[string]string{"appearance": "dark", "appearance.material": "mica"}) {
		test.Fatal("restart capture lost persisted or newly changed preferences")
	}
	next, err := client.PrepareRecorded(test.Context(), []byte(testPassphrase), syncflow.RecordedRequest{
		Enabled: true, Local: captured, AppliedRevision: restored.JournalRevision,
	}, reopenedJournal)
	if err != nil {
		test.Fatal(err)
	}
	defer next.Discard()
	preview, err := next.Preview()
	if err != nil || len(preview.Conflicts) != 0 || preview.AutoMerged["plugin:dev.example.remote"].Tombstone {
		test.Fatal("paired restart introduced a false plugin conflict or deletion")
	}
}

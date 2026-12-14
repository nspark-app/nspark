package runtime

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

type candidateBundleReader struct {
	bundle install.CandidateBundle
	policy install.BundlePolicy
}

func (r *candidateBundleReader) ReadCandidateBundle(_ context.Context, policy install.BundlePolicy) (install.CandidateBundle, error) {
	r.policy = policy
	return r.bundle, nil
}

func migrationManifest(t *testing.T, capabilities []string) manifest.Manifest {
	t.Helper()
	value, err := manifest.Parse([]byte(`{
  "format": "nspark-plugin",
  "formatVersion": 1,
  "target": "nspark",
  "id": "dev.example.migration",
  "name": "Migration",
  "version": "2.0.0",
  "entry": "bundle.js",
  "hostApiVersion": 1,
  "runtime": {"nsgo": "0.5.0"},
  "dataSchemaVersion": 2,
  "dataMigrationEntry": "migrate",
  "capabilities": ["plugin.storage"],
  "entries": [{"code": "migrate", "title": "Migrate", "mode": "none"}]
}`))
	if err != nil {
		t.Fatal(err)
	}
	value.Capabilities = capabilities
	return value
}

func openMigrationStorage(t *testing.T, id string) *pluginstorage.Plugin {
	t.Helper()
	registry, err := pluginstorage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := registry.Close(); err != nil {
			t.Errorf("storage Registry.Close() = %v", err)
		}
	})
	plugin, err := registry.Plugin(id)
	if err != nil {
		t.Fatal(err)
	}
	return plugin
}

func TestNewMigrationCreatesStorageOnlyNoUISession(t *testing.T) {
	t.Parallel()
	reader := &candidateBundleReader{bundle: install.CandidateBundle{
		Manifest: migrationManifest(t, []string{capability.Storage, capability.Network, capability.Resource}),
		Source:   "migration source",
	}}
	plugin := openMigrationStorage(t, "dev.example.migration")
	session, err := NewMigration(t.Context(), reader, "dev.example.migration", plugin, MigrationOptions{
		ManifestBytes: 1 << 16,
		BundleBytes:   1 << 16,
	})
	if err != nil {
		t.Fatalf("NewMigration() error = %v", err)
	}
	t.Cleanup(session.Close)

	if got := session.Identity(); got.PluginID != "dev.example.migration" || got.Version != "2.0.0" || got.TransactionID != "" {
		t.Fatalf("migration identity = %+v", got)
	}
	if session.entry == nil || session.EntryCompleted() == nil || session.storage == nil {
		t.Fatal("migration session lacks completion or storage bridge")
	}
	if session.filesystem != nil || session.resources != nil || session.windows != nil || session.processes != nil ||
		session.dynamicSearch != nil || !reflect.DeepEqual(session.capabilities, []string{capability.Storage}) {
		t.Fatal("migration session exposed a non-storage capability")
	}
	if slices.Contains(session.sandbox().Capabilities.Host, ResourceReadMethod) {
		t.Fatal("migration session exposed package resource access")
	}
	if slices.Contains(session.sandbox().Capabilities.Host, PluginStorageGetTempDirectoryMethod) {
		t.Fatal("迁移会话暴露了正式插件临时目录")
	}
	if reader.policy.Host.Capabilities == nil || len(reader.policy.Host.Capabilities) < 2 {
		t.Fatal("candidate read did not receive the complete compatibility support set")
	}
}

func TestNewMigrationRejectsInvalidCandidateAndDependencies(t *testing.T) {
	valid := install.CandidateBundle{Manifest: migrationManifest(t, []string{capability.Storage}), Source: "source"}
	for _, test := range []struct {
		name   string
		reader CandidateBundleReader
		id     string
		store  *pluginstorage.Plugin
		want   error
	}{
		{name: "nil reader", store: openMigrationStorage(t, "dev.example.migration"), want: ErrInvalidReader},
		{name: "nil storage", reader: &candidateBundleReader{bundle: valid}, id: valid.Manifest.ID, want: ErrStorageUnavailable},
		{name: "wrong id", reader: &candidateBundleReader{bundle: valid}, id: "dev.example.other", store: openMigrationStorage(t, valid.Manifest.ID), want: ErrInvalidMigrationBundle},
		{name: "missing storage capability", reader: &candidateBundleReader{bundle: valid}, id: valid.Manifest.ID, store: openMigrationStorage(t, valid.Manifest.ID), want: ErrInvalidMigrationBundle},
		{name: "reader failure", reader: failingCandidateReader{err: context.Canceled}, id: valid.Manifest.ID, store: openMigrationStorage(t, valid.Manifest.ID), want: context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			reader := test.reader
			if test.name == "missing storage capability" {
				reader = &candidateBundleReader{bundle: install.CandidateBundle{
					Manifest: migrationManifest(t, []string{capability.Network}), Source: "source",
				}}
			}
			session, err := NewMigration(t.Context(), reader, test.id, test.store, MigrationOptions{
				ManifestBytes: 1 << 16, BundleBytes: 1 << 16,
			})
			if session != nil {
				session.Close()
			}
			if !errors.Is(err, test.want) {
				t.Fatalf("NewMigration() error = %v, want %v", err, test.want)
			}
		})
	}
}

type failingCandidateReader struct{ err error }

func (r failingCandidateReader) ReadCandidateBundle(context.Context, install.BundlePolicy) (install.CandidateBundle, error) {
	return install.CandidateBundle{}, r.err
}

var _ CandidateBundleReader = (*candidateBundleReader)(nil)
var _ CandidateBundleReader = failingCandidateReader{}

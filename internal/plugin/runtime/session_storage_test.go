package runtime

import (
	"errors"
	"slices"
	"testing"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	pluginstorage "github.com/nspark-dev/nspark/internal/plugin/storage"
)

func TestSandboxDisablesNSGoStorageAndExposesHostStorageByGrant(t *testing.T) {
	registry, err := pluginstorage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	plugin, err := registry.Plugin("dev.example.storage")
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name    string
		enabled bool
	}{
		{name: "已授权", enabled: true},
		{name: "未授权", enabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bridge *storageBridge
			if tc.enabled {
				bridge = newStorageBridge(t.Context(), plugin)
				t.Cleanup(bridge.close)
			}
			session := &Session{storage: bridge}
			sandbox := session.sandbox()
			if sandbox.Storage != "" || !sandbox.DisableStorage {
				t.Fatalf("NSGo Storage must remain disabled: %+v", sandbox)
			}
			if sandbox.Limits == nil || sandbox.Limits.Storage != 0 {
				t.Fatalf("NSGo Storage quota = %v, want 0", sandbox.Limits)
			}
			if sandbox.Capabilities.FS != nil || sandbox.Grant.FS != nil {
				t.Fatal("plugin.storage 不应附带通用文件系统权限")
			}
			for _, method := range storageMethods() {
				if got := slices.Contains(sandbox.Capabilities.Host, method); got != tc.enabled {
					t.Errorf("Host method %q available = %v, want %v", method, got, tc.enabled)
				}
			}
		})
	}
}

func TestDynamicSandboxNeverExposesPluginStorage(t *testing.T) {
	registry, err := pluginstorage.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	plugin, err := registry.Plugin("dev.example.dynamic")
	if err != nil {
		t.Fatal(err)
	}
	storage := newStorageBridge(t.Context(), plugin)
	t.Cleanup(storage.close)
	dynamic := newDynamicSearchBridge()
	t.Cleanup(dynamic.close)
	session := &Session{storage: storage, dynamicSearch: dynamic}
	sandbox := session.sandbox()
	if sandbox.Storage != "" || !sandbox.DisableStorage {
		t.Fatalf("dynamic sandbox enabled NSGo Storage: %+v", sandbox)
	}
	for _, method := range storageMethods() {
		if slices.Contains(sandbox.Capabilities.Host, method) {
			t.Errorf("dynamic sandbox exposed %q", method)
		}
	}
}

func TestSessionRequiresStorageProviderWhenCapabilityGranted(t *testing.T) {
	store, record, _ := sessionFixture(t, "export function main() {}", func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	options := sessionOptions()
	if _, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options); !errors.Is(err, ErrStorageUnavailable) {
		t.Fatalf("New() error = %v, want ErrStorageUnavailable", err)
	}
}

func TestDynamicSessionDoesNotNeedStorageProvider(t *testing.T) {
	store, record, _ := sessionFixture(t, "export function main() {}", func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Storage}
	})
	options := sessionOptions()
	options.DynamicSearch = true
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatalf("New(dynamic search) error = %v", err)
	}
	t.Cleanup(session.Close)
	sandbox := session.sandbox()
	if sandbox.Storage != "" || !sandbox.DisableStorage {
		t.Fatalf("dynamic sandbox enabled native Storage: %+v", sandbox)
	}
	for _, method := range storageMethods() {
		if slices.Contains(sandbox.Capabilities.Host, method) {
			t.Errorf("dynamic sandbox exposed %q", method)
		}
	}
}

func storageMethods() []string {
	return []string{
		PluginStorageGetItemMethod,
		PluginStorageSetItemMethod,
		PluginStorageRemoveItemMethod,
		PluginStorageKeysMethod,
		PluginStorageClearMethod,
		PluginStorageGetTempDirectoryMethod,
	}
}

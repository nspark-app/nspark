package runtime

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nsgo-dev/nsgo/core"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

func TestDynamicSearchExcludesGrantedResource(test *testing.T) {
	store, record, _ := sessionFixture(test, "ignored", func(record *catalog.Record) {
		record.Manifest.Capabilities = []string{capability.Resource}
	})
	options := sessionOptions()
	options.DynamicSearch = true
	session, err := New(test.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(session.Close)
	if session.resources != nil || slices.Contains(session.sandbox().Capabilities.Host, ResourceReadMethod) {
		test.Fatal("dynamic search exposed package resource reads")
	}
}

type resourceReaderFunc func(context.Context, string, string, string, install.ResourcePolicy) (install.Resource, error)

func (read resourceReaderFunc) ReadResource(ctx context.Context, id, transactionID, resourcePath string,
	policy install.ResourcePolicy,
) (install.Resource, error) {
	return read(ctx, id, transactionID, resourcePath, policy)
}

func TestDecodeResourceReadRequest(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name    string
		data    any
		valid   bool
		wantErr error
	}{
		{name: "default limit", data: map[string]any{"version": 1, "path": "assets/icon.bin"}, valid: true},
		{name: "zero limit", data: map[string]any{"version": 1, "path": "assets/a%#b.bin", "maxBytes": 0}, valid: true},
		{name: "bounded limit", data: map[string]any{"version": 1, "path": "assets/icon.bin", "maxBytes": 32}, valid: true},
		{name: "unknown field", data: map[string]any{"version": 1, "path": "assets/icon.bin", "pluginID": "forged"}, wantErr: ErrResourceInvalidRequest},
		{name: "wrong version", data: map[string]any{"version": 2, "path": "assets/icon.bin"}, wantErr: ErrResourceInvalidRequest},
		{name: "absolute path", data: map[string]any{"version": 1, "path": "/secret"}, wantErr: ErrResourceInvalidRequest},
		{name: "traversal", data: map[string]any{"version": 1, "path": "assets/../secret"}, wantErr: ErrResourceInvalidRequest},
		{name: "noncanonical path", data: map[string]any{"version": 1, "path": "assets\\icon.bin"}, wantErr: ErrResourceInvalidRequest},
		{name: "empty path", data: map[string]any{"version": 1, "path": ""}, wantErr: ErrResourceInvalidRequest},
		{name: "negative limit", data: map[string]any{"version": 1, "path": "assets/icon.bin", "maxBytes": -1}, wantErr: install.ErrResourceTooLarge},
		{name: "over limit", data: map[string]any{"version": 1, "path": "assets/icon.bin", "maxBytes": ResourceMaxBytes + 1}, wantErr: install.ErrResourceTooLarge},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			request, err := decodeResourceReadRequest(testCase.data)
			if testCase.valid {
				if err != nil || request.Path == "" {
					t.Fatalf("decodeResourceReadRequest() = %+v, %v", request, err)
				}
				return
			}
			if !errors.Is(err, testCase.wantErr) {
				t.Fatalf("decodeResourceReadRequest() error = %v, want %v", err, testCase.wantErr)
			}
		})
	}
}

func TestResourceBridgeUsesSessionIdentityAndBoundedPolicy(t *testing.T) {
	t.Parallel()
	identity := Identity{PluginID: "dev.example.assets", TransactionID: "AAAAAAAAAAAAAAAAAAAAAAAAAA"}
	var gotID, gotTransaction, gotPath string
	var gotPolicy install.ResourcePolicy
	reader := resourceReaderFunc(func(_ context.Context, id, transactionID, path string,
		policy install.ResourcePolicy,
	) (install.Resource, error) {
		gotID, gotTransaction, gotPath, gotPolicy = id, transactionID, path, policy
		return install.Resource{
			Record: catalog.Record{TransactionID: transactionID, Manifest: manifest.Manifest{ID: id}},
			Path:   path,
			Data:   []byte{0, 0xff, 1},
		}, nil
	})
	bridge := newResourceBridge(t.Context(), identity, reader, 64<<10)
	resource, err := bridge.readResource(t.Context(), resourceReadRequest{Version: ResourceVersion, Path: "assets/icon.bin"})
	if err != nil {
		t.Fatal(err)
	}
	if gotID != identity.PluginID || gotTransaction != identity.TransactionID || gotPath != "assets/icon.bin" {
		t.Fatalf("reader identity = %q, %q, %q", gotID, gotTransaction, gotPath)
	}
	if gotPolicy.ManifestBytes != 64<<10 || gotPolicy.ResourceBytes != ResourceMaxBytes ||
		gotPolicy.Host.APIVersion != 1 || gotPolicy.Host.NSGoVersion != "0.5.0" ||
		!reflect.DeepEqual(gotPolicy.Host.Capabilities, capability.Supported()) {
		t.Fatalf("resource policy = %+v", gotPolicy)
	}
	if string(resource.Data) != string([]byte{0, 0xff, 1}) {
		t.Fatalf("resource data = %v", resource.Data)
	}
}

func TestResourceBridgeRejectsReaderIdentityMismatch(t *testing.T) {
	t.Parallel()
	reader := resourceReaderFunc(func(_ context.Context, id, transactionID, path string,
		_ install.ResourcePolicy,
	) (install.Resource, error) {
		return install.Resource{
			Record: catalog.Record{TransactionID: transactionID, Manifest: manifest.Manifest{ID: "forged.plugin"}},
			Path:   path,
			Data:   []byte("must not escape"),
		}, nil
	})
	bridge := newResourceBridge(t.Context(), Identity{PluginID: "dev.example.assets", TransactionID: "AAAAAAAAAAAAAAAAAAAAAAAAAA"}, reader, 64<<10)
	if _, err := bridge.readResource(t.Context(), resourceReadRequest{Version: ResourceVersion, Path: "assets/icon.bin"}); !errors.Is(err, install.ErrInvalidResource) {
		t.Fatalf("readResource() error = %v, want invalid reader identity", err)
	}
}

func TestResourceOperationErrorsHideInstallDetails(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name string
		err  error
		code string
	}{
		{name: "invalid path", err: install.ErrInvalidResourcePath, code: ResourceInvalidRequestCode},
		{name: "missing resource", err: install.ErrMissingResource, code: "ENOENT"},
		{name: "too large", err: install.ErrResourceTooLarge, code: ResourceTooLargeCode},
		{name: "store closed", err: install.ErrStoreClosed, code: ResourceClosedCode},
		{name: "timeout", err: context.DeadlineExceeded, code: core.CodeTimedOut},
		{name: "private failure", err: errors.New(`open C:\Users\private\asset.bin failed`), code: ResourceFailedCode},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			got := resourceOperationError(testCase.err)
			hostErr, ok := errors.AsType[*core.Error](got)
			if !ok || hostErr.Code != testCase.code {
				t.Fatalf("resourceOperationError() = %v, want code %q", got, testCase.code)
			}
			if got.Error() == testCase.err.Error() || strings.Contains(got.Error(), `C:\Users\private`) {
				t.Fatalf("resource error exposes internal details: %v", got)
			}
		})
	}
}

func TestResourceBridgeDetachesHostAndCancelsRead(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	canceled := make(chan struct{})
	reader := resourceReaderFunc(func(ctx context.Context, id, transactionID, path string,
		policy install.ResourcePolicy,
	) (install.Resource, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		return install.Resource{}, ctx.Err()
	})
	bridge := newResourceBridge(t.Context(), Identity{PluginID: "dev.example.assets", TransactionID: sessionTestTransaction}, reader, 64<<10)
	host := core.NewHost()
	bridge.attach(host)
	bridge.mu.Lock()
	hostContext := bridge.attached[host]
	bridge.mu.Unlock()
	bridge.handleRead(hostContext.ctx, &core.HostCall{Data: map[string]any{
		"version": ResourceVersion, "path": "assets/icon.bin",
	}})
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("resource reader did not start")
	}
	bridge.detach(host)
	select {
	case <-canceled:
	case <-time.After(time.Second):
		t.Fatal("detaching host did not cancel resource read")
	}
}

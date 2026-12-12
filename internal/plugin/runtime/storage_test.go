package runtime

import (
	"errors"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
)

func TestDecodeStorageRequest(t *testing.T) {
	tests := []struct {
		name    string
		method  string
		data    any
		want    storageRequest
		wantErr bool
	}{
		{
			name: "temporary directory", method: PluginStorageGetTempDirectoryMethod,
			data: map[string]any{"version": 1}, want: storageRequest{Version: 1},
		},
		{
			name: "temporary directory rejects namespace", method: PluginStorageGetTempDirectoryMethod,
			data: map[string]any{"version": 1, "pluginID": "dev.other.plugin"}, wantErr: true,
		},
		{
			name: "temporary directory rejects wrong version", method: PluginStorageGetTempDirectoryMethod,
			data: map[string]any{"version": 2}, wantErr: true,
		},
		{
			name:   "get allows empty key",
			method: PluginStorageGetItemMethod,
			data:   map[string]any{"version": 1, "key": ""},
			want:   storageRequest{Version: 1, Key: ""},
		},
		{
			name:   "set allows empty value",
			method: PluginStorageSetItemMethod,
			data:   map[string]any{"version": 1, "key": "k", "value": ""},
			want:   storageRequest{Version: 1, Key: "k"},
		},
		{
			name:    "missing value",
			method:  PluginStorageSetItemMethod,
			data:    map[string]any{"version": 1, "key": "k"},
			wantErr: true,
		},
		{
			name:    "unknown field",
			method:  PluginStorageGetItemMethod,
			data:    map[string]any{"version": 1, "key": "k", "pluginID": "dev.other.plugin"},
			wantErr: true,
		},
		{
			name:    "wrong version",
			method:  PluginStorageClearMethod,
			data:    map[string]any{"version": 2},
			wantErr: true,
		},
		{
			name:    "unsupported method",
			method:  "plugin.storage.dump",
			data:    map[string]any{"version": 1},
			wantErr: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeStorageRequest(test.data, test.method)
			if test.wantErr {
				if !errors.Is(err, ErrStorageInvalidRequest) {
					t.Fatalf("decodeStorageRequest() error = %v, want ErrStorageInvalidRequest", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("decodeStorageRequest() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("decodeStorageRequest() = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestStorageOperationErrorDoesNotExposeUnderlyingDetails(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		code string
	}{
		{name: "invalid request", err: ErrStorageInvalidRequest, code: StorageInvalidRequestCode},
		{name: "busy", err: ErrStorageBusy, code: StorageBusyCode},
		{name: "closed", err: ErrStorageClosed, code: StorageClosedCode},
		{name: "failure", err: errors.New(`disk failed at C:\Users\private\secret.db`), code: StorageFailedCode},
	} {
		t.Run(test.name, func(t *testing.T) {
			mapped := storageOperationError(test.err)
			var hostErr *core.Error
			if !errors.As(mapped, &hostErr) {
				t.Fatalf("storageOperationError() type = %T, want Host error", mapped)
			}
			if got := hostErr.Code; got != test.code {
				t.Fatalf("Host error code = %q, want %q", got, test.code)
			}
			if got := hostErr.Error(); got == "" || got == test.err.Error() {
				t.Fatalf("Host error message exposed details: %q", got)
			}
		})
	}
}

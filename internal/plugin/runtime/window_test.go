package runtime

import (
	"errors"
	"slices"
	"testing"
)

func TestDecodeWindowCreateRequest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		data  any
		want  windowCreateRequest
		valid bool
	}{
		{name: "defaults", data: map[string]any{"version": 1, "export": "Settings"}, valid: true,
			want: windowCreateRequest{Version: WindowVersion, Export: "Settings", Width: WindowDefaultWidth, Height: WindowDefaultHeight}},
		{name: "full", data: map[string]any{"version": 1, "title": "子窗口", "width": 800, "height": 600, "parentId": "win_x", "hidden": true, "export": "Panel", "props": map[string]any{"mode": "test"}}, valid: true,
			want: windowCreateRequest{Version: WindowVersion, Title: "子窗口", Width: 800, Height: 600, ParentID: "win_x", Hidden: true, Export: "Panel", Props: map[string]any{"mode": "test"}}},
		{name: "missing export", data: map[string]any{"version": 1}, valid: false},
		{name: "unknown field", data: map[string]any{"version": 1, "export": "Panel", "pluginID": "forged"}, valid: false},
		{name: "bad size", data: map[string]any{"version": 1, "export": "Panel", "width": WindowMaxWidth + 1}, valid: false},
		{name: "bad version", data: map[string]any{"version": 2, "export": "Panel"}, valid: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := decodeWindowCreateRequest(test.data)
			if test.valid {
				if err != nil || got.Version != test.want.Version || got.Export != test.want.Export || got.Width != test.want.Width || got.Height != test.want.Height || got.Title != test.want.Title || got.ParentID != test.want.ParentID || got.Hidden != test.want.Hidden {
					t.Fatalf("decode = %#v, %v; want %#v", got, err, test.want)
				}
				return
			}
			if !errors.Is(err, ErrWindowInvalidRequest) {
				t.Fatalf("decode error = %v, want ErrWindowInvalidRequest", err)
			}
		})
	}
}

func TestDecodeWindowManageRequest(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"show", "hide", "focus", "close"} {
		t.Run(operation, func(t *testing.T) {
			request, err := decodeWindowManageRequest(map[string]any{
				"version": 1, "windowId": "win_test", "operation": operation,
			})
			if err != nil || request.WindowID != "win_test" || request.Operation != operation {
				t.Fatalf("decode = %#v, %v", request, err)
			}
		})
	}
	for _, data := range []any{
		nil,
		map[string]any{"version": 1, "windowId": "win_test", "operation": "maximize"},
		map[string]any{"version": 1, "windowId": "win_test"},
	} {
		if _, err := decodeWindowManageRequest(data); !errors.Is(err, ErrWindowInvalidRequest) {
			t.Fatalf("invalid manage request error = %v", err)
		}
	}
}

func TestWindowBridgeMethodsAreCapabilityBound(t *testing.T) {
	t.Parallel()
	bridge := newWindowBridge("instance-test", nil)
	if got := bridge.methods(); len(got) != 2 || got[0] != WindowCreateMethod || got[1] != WindowManageMethod {
		t.Fatalf("window methods = %v", got)
	}
	bridge.close()
	if got := bridge.methods(); len(got) != 2 {
		t.Fatalf("closed bridge methods changed = %v", got)
	}
}

func TestSubwindowSandboxDisablesNativePluginStorage(t *testing.T) {
	t.Parallel()

	session := &Session{}
	sandbox := session.subwindowSandbox(nil)
	if sandbox.Storage != "" {
		t.Fatalf("NSGo Storage partition = %q, want empty", sandbox.Storage)
	}
	if !sandbox.DisableStorage {
		t.Fatal("subwindow must disable NSGo Storage")
	}
	if sandbox.Limits == nil || sandbox.Limits.Storage != 0 {
		t.Fatalf("NSGo Storage quota = %v, want 0", sandbox.Limits)
	}
	for _, method := range storageMethods() {
		if slices.Contains(sandbox.Capabilities.Host, method) {
			t.Errorf("subwindow exposed %q without a storage bridge", method)
		}
	}
}

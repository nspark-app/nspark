package runtime

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/nsgotest"

	"github.com/nspark-dev/nspark/internal/titlesearch"
)

func TestBindTitleSearch(t *testing.T) {
	store, record, _ := sessionFixture(t, "not executed", nil)
	s := newFixtureSession(t, t.Context(), store, record)
	if err := s.BindTitleSearch(nil); !errors.Is(err, ErrInvalidTitleSearch) {
		t.Fatalf("BindTitleSearch(nil) = %v", err)
	}
	root := core.NewRoot(core.RootOptions{})
	defer root.Dispose()
	search := titlesearch.New(root)
	if err := s.BindTitleSearch(search); err != nil {
		t.Fatal(err)
	}
	if err := s.BindTitleSearch(search); !errors.Is(err, ErrTitleSearchBound) {
		t.Fatalf("duplicate bind = %v", err)
	}
	bridge := s.titleSearch
	sandbox := s.sandbox()
	if sandbox.Host != bridge.host || !sandbox.DisableStorage {
		t.Fatal("binding lost independent host or enabled storage")
	}
	methods := []string{TitleSearchConfigureMethod, TitleSearchReadMethod, TitleSearchSetTextMethod}
	if !reflect.DeepEqual(sandbox.Capabilities.Host, methods) || !reflect.DeepEqual(sandbox.Grant.Host, methods) {
		t.Fatalf("host methods = %v, %v", sandbox.Capabilities.Host, sandbox.Grant.Host)
	}
	if sandbox.Capabilities == sandbox.Grant {
		t.Fatal("capabilities share a mutable value")
	}
	for _, permission := range []string{"network", "fs", "clipboard", "secrets", "openUrl"} {
		if sandbox.Capabilities.Allows(permission, "private", "read") {
			t.Errorf("search granted %q", permission)
		}
	}
	for _, name := range []string{"titleSearch", "titleSearch.*", "titleSearch.readExtra", "search.read", "fixture-private"} {
		if sandbox.Capabilities.Allows("host", name, "") {
			t.Errorf("search granted method %q", name)
		}
	}
	other := newFixtureSession(t, t.Context(), store, record)
	if other.sandbox().Host != nil || len(other.sandbox().Capabilities.Host) != 0 {
		t.Fatalf("unbound session host = %v, methods = %v", other.sandbox().Host, other.sandbox().Capabilities.Host)
	}
	if err := other.BindTitleSearch(titlesearch.New(root)); err != nil {
		t.Fatal(err)
	}
	if other.titleSearch.host == bridge.host {
		t.Fatal("sessions share a host")
	}
	s.Close()
	waitSessionClosed(t, s)
	assertTitleSearchReleased(t, s, bridge)
	bridge.handle(&core.HostCall{
		Name: TitleSearchSetTextMethod,
		Data: map[string]any{"version": 1, "text": "late"},
	})
	if search.Query() != "" {
		t.Fatal("captured closed handler changed old search")
	}
	if err := s.BindTitleSearch(search); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed BindTitleSearch = %v", err)
	}
}

// TestBindTitleSearchRequiresLiveOwner 验证 Mount 前绑定及跨作用域拒绝，不执行源码。
func TestBindTitleSearchRequiresLiveOwner(t *testing.T) {
	store, record, _ := sessionFixture(t, "not executed", nil)
	s := newFixtureSession(t, t.Context(), store, record)
	foreign := core.NewRoot(core.RootOptions{})
	defer foreign.Dispose()
	search := titlesearch.New(foreign)
	if err := s.BindTitleSearch(search); err != nil {
		t.Fatal(err)
	}
	app := nsgotest.Start(t, func(cx *core.Scope) core.Node {
		if node, err := s.Mount(cx); node != nil || !errors.Is(err, ErrInvalidTitleSearch) {
			t.Errorf("foreign Mount = %v, %v", node, err)
		}
		return core.Text{Content: "host"}
	})
	app.Settle()
	if s.State().Phase != PhaseReady {
		t.Fatal("invalid mount consumed session")
	}
	s.Close()
	waitSessionClosed(t, s)

	closedRoot := core.NewRoot(core.RootOptions{})
	closedSearch := titlesearch.New(closedRoot)
	closedRoot.Dispose()
	other := newFixtureSession(t, t.Context(), store, record)
	if err := other.BindTitleSearch(closedSearch); !errors.Is(err, ErrInvalidTitleSearch) {
		t.Fatalf("disposed search bind = %v", err)
	}
	var zero Session
	if err := zero.BindTitleSearch(nil); !errors.Is(err, ErrClosed) {
		t.Fatalf("zero bind = %v", err)
	}
}

func assertTitleSearchReleased(t *testing.T, s *Session, bridge *titleSearchBridge) {
	t.Helper()
	s.mu.Lock()
	retained := s.titleSearch != nil
	s.mu.Unlock()
	bridge.mu.Lock()
	defer bridge.mu.Unlock()
	if retained || bridge.search != nil || bridge.remove != nil || !bridge.isClosed.Load() {
		t.Fatal("closed session retained bridge/search/listener")
	}
}

func TestDecodeTitleSearchRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		method string
		data   any
		valid  bool
	}{
		{name: "read", method: TitleSearchReadMethod, data: map[string]any{"version": float64(1)}, valid: true},
		{name: "configure default visibility", method: TitleSearchConfigureMethod,
			data: map[string]any{"version": 1, "placeholder": "搜索…"}, valid: true},
		{name: "configure hidden", method: TitleSearchConfigureMethod,
			data: map[string]any{"version": 1, "placeholder": "", "visible": false}, valid: true},
		{name: "configure unicode boundary", method: TitleSearchConfigureMethod,
			data: map[string]any{"version": 1, "placeholder": strings.Repeat("😀", 128)}, valid: true},
		{name: "text unicode boundary", method: TitleSearchSetTextMethod,
			data: map[string]any{"version": 1, "text": strings.Repeat("😀", 4096)}, valid: true},
		{name: "empty text", method: TitleSearchSetTextMethod,
			data: map[string]any{"version": 1, "text": ""}, valid: true},
		{name: "unknown method", method: "titleSearch.readExtra", data: map[string]any{"version": 1}},
		{name: "nil read", method: TitleSearchReadMethod},
		{name: "read array", method: TitleSearchReadMethod, data: []any{1}},
		{name: "missing version", method: TitleSearchReadMethod, data: map[string]any{}},
		{name: "wrong version", method: TitleSearchReadMethod, data: map[string]any{"version": 2}},
		{name: "fractional version", method: TitleSearchReadMethod, data: map[string]any{"version": 1.1}},
		{name: "string version", method: TitleSearchReadMethod, data: map[string]any{"version": "1"}},
		{name: "wrong case", method: TitleSearchReadMethod, data: map[string]any{"Version": 1}},
		{name: "read unknown", method: TitleSearchReadMethod, data: map[string]any{"version": 1, "pluginID": "forged"}},
		{name: "missing placeholder", method: TitleSearchConfigureMethod, data: map[string]any{"version": 1}},
		{name: "null placeholder", method: TitleSearchConfigureMethod,
			data: map[string]any{"version": 1, "placeholder": nil}},
		{name: "configure unknown", method: TitleSearchConfigureMethod,
			data: map[string]any{"version": 1, "placeholder": "search", "focus": true}},
		{name: "null visible", method: TitleSearchConfigureMethod,
			data: map[string]any{"version": 1, "placeholder": "search", "visible": nil}},
		{name: "string visible", method: TitleSearchConfigureMethod,
			data: map[string]any{"version": 1, "placeholder": "search", "visible": "true"}},
		{name: "configure unicode overflow", method: TitleSearchConfigureMethod,
			data: map[string]any{"version": 1, "placeholder": strings.Repeat("😀", 129)}},
		{name: "missing text", method: TitleSearchSetTextMethod, data: map[string]any{"version": 1}},
		{name: "text type", method: TitleSearchSetTextMethod, data: map[string]any{"version": 1, "text": 1}},
		{name: "text unknown", method: TitleSearchSetTextMethod,
			data: map[string]any{"version": 1, "text": "search", "visible": true}},
		{name: "text unicode overflow", method: TitleSearchSetTextMethod,
			data: map[string]any{"version": 1, "text": strings.Repeat("😀", 4097)}},
		{name: "invalid utf8", method: TitleSearchSetTextMethod,
			data: map[string]any{"version": 1, "text": "\xff"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := decodeTitleSearchRequest(tc.method, tc.data)
			if (err == nil) != tc.valid {
				t.Fatalf("decode = %v, want valid %v", err, tc.valid)
			}
		})
	}
}

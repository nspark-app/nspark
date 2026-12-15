package runtime

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nsgo-dev/nsgo/core"
	"github.com/nsgo-dev/nsgo/tsx"

	"github.com/nspark-dev/nspark/internal/plugin/capability"
	"github.com/nspark-dev/nspark/internal/plugin/catalog"
	"github.com/nspark-dev/nspark/internal/plugin/install"
	"github.com/nspark-dev/nspark/internal/plugin/manifest"
)

const sessionTestID = "dev.fixture.runtime"
const sessionTestTransaction = "CCCCCCCCCCCCCCCCCCCCCCCCCC"

func sessionOptions() Options {
	return Options{ManifestBytes: 64 << 10, BundleBytes: 1 << 20}
}

// sessionFixture 仅在独立临时目录构造既有已启用状态，不增加启用/授权生产 API。
// 默认测试只读取文本；真正执行的自制 TSX 另以 integration 标签隔离。
func sessionFixture(
	t *testing.T,
	source string,
	change func(*catalog.Record),
) (*install.Store, catalog.Record, string) {
	t.Helper()
	if goruntime.GOOS != "windows" {
		t.Skip("installed runtime fixtures require the Windows Store")
	}
	root := t.TempDir()
	directory, err := catalog.VersionDirectory(sessionTestID, "1.0.0", sessionTestTransaction)
	if err != nil {
		t.Fatal(err)
	}
	record := catalog.Record{
		FormatVersion: catalog.RecordFormatVersion, TransactionID: sessionTestTransaction,
		Directory: directory, Enabled: true,
		Source: catalog.Source{Kind: catalog.SourceLocal, Name: "runtime-fixture.nspp"},
		Manifest: manifest.Manifest{
			Format: manifest.Format, FormatVersion: manifest.FormatVersion, Target: manifest.Target,
			ID: sessionTestID, Name: "受控运行夹具", Version: "1.0.0", Entry: "ui/bundle.js",
			HostAPIVersion: 1, Runtime: manifest.Runtime{NSGo: "0.5.0"},
		},
	}
	if change != nil {
		change(&record)
	}
	metadata, err := catalog.Encode(record)
	if err != nil {
		t.Fatal(err)
	}
	record, err = catalog.Parse(metadata)
	if err != nil {
		t.Fatal(err)
	}
	manifestData, err := json.Marshal(record.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	for logical, data := range map[string][]byte{
		record.Manifest.ID + "/current.json":           metadata,
		record.Directory + "/" + manifest.Filename:     manifestData,
		record.Directory + "/" + record.Manifest.Entry: []byte(source),
	} {
		path := filepath.Join(root, filepath.FromSlash(logical))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	store, err := install.OpenStore(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("close fixture Store: %v", err)
		}
	})
	return store, record, root
}

func newFixtureSession(t *testing.T, ctx context.Context, store *install.Store, record catalog.Record) *Session {
	t.Helper()
	options := sessionOptions()
	options.Storage = store
	s, err := New(ctx, store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func waitSessionClosed(t *testing.T, s *Session) {
	t.Helper()
	select {
	case <-s.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("session did not finish closing")
	}
	if got := s.State().Phase; got != PhaseClosed {
		t.Fatalf("phase after Done = %v", got)
	}
	assertSessionReleased(t, s)
}

// assertSessionReleased 检查 Done 的资源合同，不依赖 GC 时机或内存用量推测。
func assertSessionReleased(t *testing.T, s *Session) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.source != "" || s.owner != nil || s.view != nil || s.life != nil || s.cancel != nil || s.stop != nil || s.filesystem != nil || s.resources != nil {
		t.Fatal("closed session retained source, graph, runtime or lifecycle references")
	}
}

func assertSessionErrorSnapshot(t *testing.T, err error, marker string) {
	t.Helper()
	if _, ok := errors.AsType[errorSnapshot](err); !ok {
		t.Fatalf("diagnostic retained a non-snapshot error: %T", err)
	}
	if !strings.Contains(err.Error(), marker) || len(err.Error()) > maxErrorSnapshotBytes || !utf8.ValidString(err.Error()) {
		t.Fatalf("invalid diagnostic text: %q", err.Error())
	}
	if errors.Unwrap(err) != nil {
		t.Fatal("diagnostic retained its original error chain")
	}
	if _, ok := errors.AsType[*core.PanicError](err); ok {
		t.Fatal("diagnostic retained a graph panic and its script value")
	}
}

func TestSnapshotError(t *testing.T) {
	t.Parallel()
	failure := errors.New("fixture failure")
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{name: "nil"},
		{name: "normal close", err: ErrClosed},
		{name: "view disposal", err: fmt.Errorf("disposed: %w", tsx.ErrViewClosed)},
		{name: "canceled", err: context.Canceled, want: context.Canceled},
		{name: "wrapped canceled", err: fmt.Errorf("cancel: %w", context.Canceled), want: context.Canceled},
		{name: "deadline", err: context.DeadlineExceeded, want: context.DeadlineExceeded},
		{name: "wrapped deadline", err: fmt.Errorf("timeout: %w", context.DeadlineExceeded), want: context.DeadlineExceeded},
		{name: "plain error", err: failure, want: errorSnapshot("fixture failure")},
		{name: "empty error", err: errors.New(""), want: errorSnapshot("")},
		{name: "panic", err: &core.PanicError{Value: failure}, want: errorSnapshot("panic: fixture failure\n\n")},
		{name: "limit", err: errors.New(strings.Repeat("x", maxErrorSnapshotBytes)),
			want: errorSnapshot(strings.Repeat("x", maxErrorSnapshotBytes))},
		{name: "large", err: errors.New(strings.Repeat("x", maxErrorSnapshotBytes*2)),
			want: errorSnapshot(strings.Repeat("x", maxErrorSnapshotBytes))},
		{name: "multibyte boundary", err: errors.New(strings.Repeat("x", maxErrorSnapshotBytes-1) + "中"),
			want: errorSnapshot(strings.Repeat("x", maxErrorSnapshotBytes-1))},
		{name: "invalid bytes", err: errors.New("before\xffafter"), want: errorSnapshot("beforeafter")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := snapshotError(tc.err)
			if !errors.Is(got, tc.want) {
				t.Fatalf("snapshotError = %v (%T), want %v (%T)", got, got, tc.want, tc.want)
			}
			if _, ok := errors.AsType[errorSnapshot](tc.want); ok {
				assertSessionErrorSnapshot(t, got, "")
				if errors.Is(got, tc.err) {
					t.Fatal("snapshot retained the input error identity")
				}
			}
		})
	}
}

func TestNewReadsFixedBundleWithoutExecuting(t *testing.T) {
	t.Parallel()
	const source = "throw new Error('New must not execute the entry');"
	store, record, root := sessionFixture(t, source, nil)
	current := filepath.Join(root, sessionTestID, "current.json")
	before, err := os.ReadFile(current)
	if err != nil {
		t.Fatal(err)
	}
	s := newFixtureSession(t, t.Context(), store, record)
	if state := s.State(); state.Phase != PhaseReady || state.Err != nil {
		t.Fatalf("new state = %+v", state)
	}
	if s.view != nil || s.source != source {
		t.Fatal("New executed or replaced the fixed source")
	}
	identity := s.Identity()
	if identity.PluginID != sessionTestID || identity.Version != "1.0.0" ||
		identity.TransactionID != sessionTestTransaction || len(identity.InstanceID) < 26 {
		t.Fatalf("identity = %+v", identity)
	}
	identity.PluginID, identity.InstanceID = "modified", "modified"
	if s.Identity().PluginID != sessionTestID || s.Identity().InstanceID == "modified" {
		t.Fatal("returned identity changed the session")
	}
	other := newFixtureSession(t, t.Context(), store, record)
	if s.Identity().InstanceID == other.Identity().InstanceID {
		t.Fatal("two sessions reused an instance identity")
	}
	after, err := os.ReadFile(current)
	if err != nil || string(after) != string(before) || !reflect.DeepEqual(store.Snapshot(), []catalog.Record{record}) {
		t.Fatalf("New changed the installation: %v", err)
	}
	s.Close()
	waitSessionClosed(t, s)
	if s.source != "" || s.owner != nil || s.view != nil || s.State().Err != nil {
		t.Fatal("unmounted close retained resources or reported failure")
	}
}

func TestNewRejectsIneligibleInstallations(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*catalog.Record)
		id     string
		tx     string
		want   error
	}{
		{name: "missing", id: "dev.fixture.missing", tx: sessionTestTransaction, want: install.ErrPluginNotInstalled},
		{name: "disabled", change: func(r *catalog.Record) { r.Enabled = false }, want: install.ErrPluginDisabled},
		{name: "old transaction", tx: "DDDDDDDDDDDDDDDDDDDDDDDDDD", want: install.ErrTransactionConflict},
		{name: "unsupported capability", change: func(r *catalog.Record) {
			r.Manifest.Capabilities = []string{"screen.capture"}
		}, want: manifest.ErrUnsupportedCapability},
		{name: "host API", change: func(r *catalog.Record) {
			r.Manifest.HostAPIVersion = 2
		}, want: manifest.ErrIncompatibleHostAPI},
		{name: "runtime", change: func(r *catalog.Record) {
			r.Manifest.Runtime.NSGo = "0.4.0"
		}, want: manifest.ErrIncompatibleNSGo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record, _ := sessionFixture(t, "throw new Error('must not run');", tc.change)
			id, tx := tc.id, tc.tx
			if id == "" {
				id = record.Manifest.ID
			}
			if tx == "" {
				tx = record.TransactionID
			}
			s, err := New(t.Context(), store, id, tx, sessionOptions())
			if !errors.Is(err, tc.want) || s != nil {
				t.Fatalf("New() = %v, %v; want nil, %v", s, err, tc.want)
			}
		})
	}
}

func TestNewRejectsDataMigrationEntry(t *testing.T) {
	t.Parallel()

	store, record, _ := sessionFixture(t, "throw new Error('migration entry must not run');", func(r *catalog.Record) {
		r.Manifest.DataSchemaVersion = 1
		r.Manifest.DataMigrationEntry = "migrate"
		r.Manifest.Capabilities = []string{"plugin.storage"}
		r.Manifest.Entries = []manifest.Entry{{Code: "migrate", Title: "数据迁移", Mode: manifest.EntryModeNone}}
	})
	options := sessionOptions()
	options.Storage = store
	options.EntryCode = "migrate"
	options.RunWithoutUI = true
	if _, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options); !errors.Is(err, ErrInvalidEntryMode) {
		t.Fatalf("New(migration entry) error = %v, want ErrInvalidEntryMode", err)
	}
}

func TestSessionClipboardCapabilityRequiresReadAndWrite(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name     string
		granted  []string
		wantOpen bool
	}{
		{name: "neither"},
		{name: "read only", granted: []string{capability.ClipboardRead}},
		{name: "write only", granted: []string{capability.ClipboardWrite}},
		{name: "both", granted: []string{capability.ClipboardRead, capability.ClipboardWrite}, wantOpen: true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			session := &Session{capabilities: testCase.granted}
			if got := session.sandbox().Capabilities.Clipboard; got != testCase.wantOpen {
				t.Fatalf("session sandbox Clipboard = %t, want %t", got, testCase.wantOpen)
			}
			if got := session.subwindowSandbox(core.NewHost()).Capabilities.Clipboard; got != testCase.wantOpen {
				t.Fatalf("subwindow sandbox Clipboard = %t, want %t", got, testCase.wantOpen)
			}
		})
	}
}

func TestNewRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	s, err := New(nil, nil, sessionTestID, sessionTestTransaction, sessionOptions())
	if s != nil || !errors.Is(err, ErrInvalidContext) {
		t.Fatalf("New(nil context) = %v, %v", s, err)
	}
	s, err = New(t.Context(), nil, sessionTestID, sessionTestTransaction, sessionOptions())
	if s != nil || !errors.Is(err, ErrInvalidReader) {
		t.Fatalf("New(nil reader) = %v, %v", s, err)
	}
	store, record, _ := sessionFixture(t, "not even JavaScript", nil)
	s, err = New(t.Context(), store, sessionTestID, sessionTestTransaction, Options{})
	if s != nil || !errors.Is(err, install.ErrInvalidBundlePolicy) {
		t.Fatalf("New(zero limits) = %v, %v", s, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	s, err = New(ctx, store, record.Manifest.ID, record.TransactionID, sessionOptions())
	if s != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("New(canceled context) = %v, %v", s, err)
	}
	s, err = New(t.Context(), store, sessionTestID, "", sessionOptions())
	if s != nil || !errors.Is(err, install.ErrTransactionConflict) {
		t.Fatalf("New(empty transaction) = %v, %v", s, err)
	}
}

func TestNewValidatesNoUIEntryMode(t *testing.T) {
	t.Parallel()

	store, record, _ := sessionFixture(t, "void 0;", nil)
	options := sessionOptions()
	options.EntryCode = "quick"
	options.RunWithoutUI = true
	if session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options); session != nil ||
		!errors.Is(err, ErrInvalidEntryMode) {
		t.Fatalf("New() without a none-mode entry = %v, %v", session, err)
	}

	store, record, _ = sessionFixture(t, "void 0;", func(record *catalog.Record) {
		record.Manifest.Entries = []manifest.Entry{{Code: "quick", Title: "快速处理", Mode: manifest.EntryModeNone}}
	})
	uiOptions := options
	uiOptions.RunWithoutUI = false
	if session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, uiOptions); session != nil ||
		!errors.Is(err, ErrInvalidEntryMode) {
		t.Fatalf("New() with mode=none as a UI entry = %v, %v", session, err)
	}
	unknownOptions := options
	unknownOptions.EntryCode = "missing"
	if session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, unknownOptions); session != nil ||
		!errors.Is(err, ErrInvalidEntryMode) {
		t.Fatalf("New() with an unknown entry code = %v, %v", session, err)
	}
	session, err := New(t.Context(), store, record.Manifest.ID, record.TransactionID, options)
	if err != nil {
		t.Fatalf("New() with a none-mode entry error = %v", err)
	}
	if session.EntryCompleted() == nil {
		t.Fatal("EntryCompleted() = nil for no-ui session")
	}
	session.Close()
	waitSessionClosed(t, session)
}

func TestSessionCancelBeforeMount(t *testing.T) {
	t.Parallel()
	store, record, _ := sessionFixture(t, "throw new Error('must not run');", nil)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	s := newFixtureSession(t, ctx, store, record)
	why := errors.New("fixture session canceled")
	cancel(why)
	waitSessionClosed(t, s)
	state := s.State()
	assertSessionErrorSnapshot(t, state.Err, why.Error())
	if errors.Is(state.Err, why) {
		t.Fatal("diagnostic retained the original cancellation cause")
	}
	s.Close()
	if s.State().Err != state.Err {
		t.Fatal("normal Close replaced cancellation")
	}
}

func TestSessionCancelSentinels(t *testing.T) {
	for _, tc := range []struct {
		name string
		why  error
	}{
		{name: "canceled", why: context.Canceled},
		{name: "deadline", why: context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, record, _ := sessionFixture(t, "not executed", nil)
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			s := newFixtureSession(t, ctx, store, record)
			cancel(fmt.Errorf("controlled cause: %w", tc.why))
			waitSessionClosed(t, s)
			if !errors.Is(s.State().Err, tc.why) {
				t.Fatalf("cancellation classification = %v, want %v", s.State().Err, tc.why)
			}
		})
	}
}

func TestSessionFailureDetachesErrorChain(t *testing.T) {
	t.Parallel()
	store, record, _ := sessionFixture(t, "not executed", nil)
	s := newFixtureSession(t, t.Context(), store, record)
	s.mu.Lock()
	life := s.life
	s.mu.Unlock()
	original := &core.PanicError{Value: errors.New("owned-error-fixture")}
	s.requestClose(original)
	waitSessionClosed(t, s)
	assertSessionErrorSnapshot(t, s.State().Err, "owned-error-fixture")
	assertSessionErrorSnapshot(t, context.Cause(life), "owned-error-fixture")
	if life.Err() == nil || errors.Is(s.State().Err, original) || errors.Is(context.Cause(life), original) {
		t.Fatal("session cancellation retained the original error")
	}
	original.Value = errors.New("changed-after-closing")
	assertSessionErrorSnapshot(t, s.State().Err, "owned-error-fixture")
	assertSessionErrorSnapshot(t, context.Cause(life), "owned-error-fixture")
}

func TestSessionConcurrentCloseBeforeMount(t *testing.T) {
	t.Parallel()
	store, record, _ := sessionFixture(t, "not JavaScript", nil)
	s := newFixtureSession(t, t.Context(), store, record)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(s.Close)
	}
	wg.Wait()
	waitSessionClosed(t, s)
	if s.State().Err != nil {
		t.Fatalf("repeated normal Close reported %v", s.State().Err)
	}
}

func TestSessionConstructionCloseInterleavings(t *testing.T) {
	t.Parallel()
	store, record, _ := sessionFixture(t, "not executed", nil)
	const attempts = 32
	var wg sync.WaitGroup
	for range attempts {
		wg.Go(func() {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, err := New(ctx, store, record.Manifest.ID, record.TransactionID, sessionOptions())
			if err != nil {
				t.Errorf("New = %v", err)
				return
			}
			s.Close()
			select {
			case <-s.Done():
			case <-time.After(3 * time.Second):
				t.Error("concurrent construction/close did not complete")
			}
		})
	}
	wg.Wait()
}

func TestSessionMountRejectsInvalidOwner(t *testing.T) {
	t.Parallel()
	store, record, _ := sessionFixture(t, "not JavaScript", nil)
	s := newFixtureSession(t, t.Context(), store, record)
	if node, err := s.Mount(nil); node != nil || !errors.Is(err, ErrInvalidOwner) {
		t.Fatalf("Mount(nil) = %v, %v", node, err)
	}
	if s.State().Phase != PhaseReady {
		t.Fatal("invalid owner consumed the session")
	}
	var zero Session
	if node, err := zero.Mount(nil); node != nil || !errors.Is(err, ErrClosed) {
		t.Fatalf("zero Mount(nil) = %v, %v", node, err)
	}
	zero.Close()
}

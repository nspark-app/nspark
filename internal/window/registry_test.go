package window

import (
	"errors"
	"testing"
)

type fakeHandle struct {
	closed  bool
	shown   bool
	focused bool
}

func (h *fakeHandle) Show()        { h.shown = true }
func (h *fakeHandle) Hide()        { h.shown = false }
func (h *fakeHandle) Focus()       { h.focused = true }
func (h *fakeHandle) Close()       { h.closed = true }
func (h *fakeHandle) Closed() bool { return h.closed }

func TestRegistryScopesLookupByOwner(t *testing.T) {
	t.Parallel()
	registry := New(2)
	handle := new(fakeHandle)
	id, err := registry.Register("instance-a", "", handle)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Lookup("instance-b", id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross owner lookup = %v, want ErrNotFound", err)
	}
	got, err := registry.Lookup("instance-a", id)
	if err != nil || got.ID != id || got.Handle != handle {
		t.Fatalf("owner lookup = %#v, %v", got, err)
	}
}

func TestRegistryRemovesClosedWindows(t *testing.T) {
	t.Parallel()
	registry := New(1)
	handle := new(fakeHandle)
	id, err := registry.Register("instance-a", "", handle)
	if err != nil {
		t.Fatal(err)
	}
	handle.Close()
	if _, err := registry.Lookup("instance-a", id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("closed lookup = %v, want ErrNotFound", err)
	}
	if registry.Count() != 0 {
		t.Fatalf("closed window remains registered: %v", registry.Count())
	}
}

func TestRegistryRemovesOwnerAndKeepsHandlesForCleanup(t *testing.T) {
	t.Parallel()
	registry := New(3)
	first, second := new(fakeHandle), new(fakeHandle)
	if _, err := registry.Register("instance-a", "", first); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Register("instance-a", "", second); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Register("instance-b", "", new(fakeHandle)); err != nil {
		t.Fatal(err)
	}
	records := registry.RemoveOwner("instance-a")
	if len(records) != 2 || registry.OwnerCount("instance-a") != 0 || registry.Count() != 1 {
		t.Fatalf("remove owner records = %d, owner count = %d, total = %d", len(records), registry.OwnerCount("instance-a"), registry.Count())
	}
	for _, record := range records {
		record.Handle.Close()
	}
	if !first.closed || !second.closed {
		t.Fatal("owner cleanup did not close every returned handle")
	}
}

func TestRegistryEnforcesLimit(t *testing.T) {
	t.Parallel()
	registry := New(1)
	if _, err := registry.Register("instance-a", "", new(fakeHandle)); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Register("instance-a", "", new(fakeHandle)); !errors.Is(err, ErrLimit) {
		t.Fatalf("second register = %v, want ErrLimit", err)
	}
}

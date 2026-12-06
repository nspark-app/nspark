package catalog

import (
	"errors"
	"sync"
	"testing"
)

func TestCatalogReplaceLookupSnapshot(t *testing.T) {
	t.Parallel()

	c := New()
	alpha := testRecord("dev.example.alpha", "0.1.0", validTx, false)
	beta := testRecord("dev.example.beta", "0.2.0", validTx, true)

	if err := c.Replace([]Record{beta, alpha}); err != nil {
		t.Fatalf("Replace() error = %v", err)
	}

	snapshot := c.Snapshot()
	if len(snapshot) != 2 {
		t.Fatalf("Snapshot() length = %d, want 2", len(snapshot))
	}
	if snapshot[0].Manifest.ID != "dev.example.alpha" || snapshot[1].Manifest.ID != "dev.example.beta" {
		t.Fatalf("Snapshot() not sorted by id: %q, %q",
			snapshot[0].Manifest.ID, snapshot[1].Manifest.ID)
	}

	got, ok := c.Lookup("dev.example.alpha")
	if !ok {
		t.Fatal("Lookup(alpha) = false")
	}
	if got.Enabled {
		t.Fatal("Lookup(alpha).Enabled = true, want false")
	}

	// Lookup 返回深复制，修改切片不能影响目录。
	got.Manifest.Keywords[0] = "changed"
	again, ok := c.Lookup("dev.example.alpha")
	if !ok || again.Manifest.Keywords[0] != "keyword" {
		t.Fatalf("Lookup() returned shared slice: %v", again.Manifest.Keywords)
	}

	// Snapshot 返回深复制，修改快照不能影响后续快照。
	snapshot[0].Manifest.Keywords[0] = "changed"
	fresh := c.Snapshot()
	if fresh[0].Manifest.Keywords[0] != "keyword" {
		t.Fatalf("Snapshot() returned shared slice: %v", fresh[0].Manifest.Keywords)
	}

	if _, ok := c.Lookup("dev.example.missing"); ok {
		t.Fatal("Lookup(missing) = true, want false")
	}
}

func TestCatalogReplaceCopiesInput(t *testing.T) {
	t.Parallel()

	c := New()
	record := testRecord("dev.example.alpha", "0.1.0", validTx, false)
	records := []Record{record}
	if err := c.Replace(records); err != nil {
		t.Fatalf("Replace() error = %v", err)
	}

	// 修改调用方输入不应影响已发布快照。
	records[0].Manifest.Keywords[0] = "mutated"
	got, ok := c.Lookup("dev.example.alpha")
	if !ok || got.Manifest.Keywords[0] != "keyword" {
		t.Fatalf("Replace() stored caller slice: %v", got.Manifest.Keywords)
	}
}

func TestCatalogDuplicateIDRejectsWholeSnapshot(t *testing.T) {
	t.Parallel()

	c := New()
	old := testRecord("dev.example.alpha", "0.1.0", validTx, false)
	if err := c.Replace([]Record{old}); err != nil {
		t.Fatalf("Replace() error = %v", err)
	}

	duplicate := []Record{
		testRecord("dev.example.alpha", "0.2.0", validTx, false),
		testRecord("dev.example.alpha", "0.3.0", validTx, false),
	}
	if err := c.Replace(duplicate); !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("Replace() error = %v, want ErrDuplicateID", err)
	}

	snapshot := c.Snapshot()
	if len(snapshot) != 1 || snapshot[0].Manifest.Version != "0.1.0" {
		t.Fatalf("old snapshot not preserved: %+v", snapshot)
	}
}

func TestCatalogInvalidRecordRejectsWholeSnapshot(t *testing.T) {
	t.Parallel()

	c := New()
	old := testRecord("dev.example.alpha", "0.1.0", validTx, false)
	if err := c.Replace([]Record{old}); err != nil {
		t.Fatalf("Replace() error = %v", err)
	}

	valid := testRecord("dev.example.beta", "0.2.0", validTx, false)
	invalid := testRecord("dev.example.gamma", "0.3.0", validTx, false)
	invalid.Directory = "dev.example.gamma/versions/0.9.9-" + validTx

	if err := c.Replace([]Record{valid, invalid}); !errors.Is(err, ErrInvalidDirectory) {
		t.Fatalf("Replace() error = %v, want ErrInvalidDirectory", err)
	}

	snapshot := c.Snapshot()
	if len(snapshot) != 1 || snapshot[0].Manifest.ID != "dev.example.alpha" {
		t.Fatalf("old snapshot not preserved after failed Replace: %+v", snapshot)
	}
}

func TestCatalogZeroValue(t *testing.T) {
	t.Parallel()

	var c Catalog
	if _, ok := c.Lookup("dev.example.alpha"); ok {
		t.Fatal("Lookup() on empty zero-value Catalog = true")
	}
	if snapshot := c.Snapshot(); len(snapshot) != 0 {
		t.Fatalf("Snapshot() on zero-value Catalog = %+v", snapshot)
	}

	record := testRecord("dev.example.alpha", "0.1.0", validTx, false)
	if err := c.Replace([]Record{record}); err != nil {
		t.Fatalf("Replace() on zero-value Catalog error = %v", err)
	}
	if _, ok := c.Lookup("dev.example.alpha"); !ok {
		t.Fatal("Lookup() after Replace = false")
	}
}

func TestCatalogNilReceiver(t *testing.T) {
	t.Parallel()

	var c *Catalog
	if _, ok := c.Lookup("dev.example.alpha"); ok {
		t.Fatal("Lookup() on nil Catalog = true")
	}
	if snapshot := c.Snapshot(); snapshot != nil {
		t.Fatalf("Snapshot() on nil Catalog = %+v", snapshot)
	}
	if err := c.Replace(nil); !errors.Is(err, errNilCatalog) {
		t.Fatalf("Replace() on nil Catalog error = %v, want errNilCatalog", err)
	}
}

func TestCatalogConcurrentAccess(t *testing.T) {
	t.Parallel()

	c := New()
	alpha := testRecord("dev.example.alpha", "0.1.0", validTx, false)
	beta := testRecord("dev.example.beta", "0.2.0", validTx, true)
	if err := c.Replace([]Record{alpha}); err != nil {
		t.Fatalf("Replace() error = %v", err)
	}

	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				switch (worker + i) % 4 {
				case 0:
					_ = c.Replace([]Record{alpha})
				case 1:
					_ = c.Replace([]Record{alpha, beta})
				case 2:
					if record, ok := c.Lookup("dev.example.alpha"); ok {
						_ = record.Manifest.Keywords
					}
				case 3:
					_ = c.Snapshot()
				}
			}
		}(worker)
	}
	wg.Wait()
}

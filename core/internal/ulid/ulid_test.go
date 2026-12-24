package ulid

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestULIDFormatOrderAndTime(t *testing.T) {
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 123000000, time.UTC)
	a := NewAt(t0)
	b := NewAt(t0)
	if len(a) != EncodedSize || len(b) != EncodedSize {
		t.Fatalf("bad length %d %d", len(a), len(b))
	}
	if !Valid(a) || !Valid(b) {
		t.Fatalf("generated ULID invalid: %q %q", a, b)
	}
	pt, err := ParseTime(a)
	if err != nil {
		t.Fatalf("parse time: %v", err)
	}
	if pt.UnixMilli() != t0.UnixMilli() {
		t.Fatalf("time mismatch: %d != %d", pt.UnixMilli(), t0.UnixMilli())
	}
	if !Valid("01ARZ3NDEKTSV4RRFFQ69G5FAV") {
		t.Fatal("canonical ULID should be valid")
	}
	if Valid("01ARZ3NDEKTSV4RRFFQ69G5FA") || Valid("81ARZ3NDEKTSV4RRFFQ69G5FAV") || Valid(strings.Repeat("I", 26)) {
		t.Fatal("invalid ULID accepted")
	}
	if _, err := ParseTime("bad"); err == nil {
		t.Fatal("expected parse error")
	}
}

func TestULIDMonotonicConcurrent(t *testing.T) {
	const workers = 8
	const per = 200
	var mu sync.Mutex
	seen := make(map[string]struct{}, workers*per)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				id := New()
				if !Valid(id) {
					t.Errorf("invalid id %q", id)
					return
				}
				mu.Lock()
				if _, dup := seen[id]; dup {
					t.Errorf("duplicate id %q", id)
				}
				seen[id] = struct{}{}
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if len(seen) != workers*per {
		t.Fatalf("expected %d ids, got %d", workers*per, len(seen))
	}
}

package vfs

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestThumbConcurrency(t *testing.T) {
	for cpus, want := range map[int]int{0: 1, 1: 1, 2: 1, 4: 2, 8: 4, 32: 4} {
		if got := thumbConcurrency(cpus); got != want {
			t.Errorf("thumbConcurrency(%d) = %d, want %d", cpus, got, want)
		}
	}
	if n := cap(thumbSlots); n < 1 || n > 4 {
		t.Fatalf("thumbSlots allows %d at once", n)
	}
}

// A full set of slots makes the next thumbnail wait; the wait ends when a slot frees or when the
// viewer goes away, and a viewer that left never takes a slot.
func TestThumbSlotsWaitAndGiveUp(t *testing.T) {
	s := newSlots(2)
	ctx := context.Background()
	if err := s.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.acquire(ctx); err != nil {
		t.Fatal(err)
	}

	gone, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if err := s.acquire(gone); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a third thumbnail with both slots busy: %v, want it to give up with the request", err)
	}
	if len(s) != 2 {
		t.Fatalf("%d slots taken after a viewer gave up, want 2", len(s))
	}

	got := make(chan error, 1)
	go func() { got <- s.acquire(ctx) }()
	select {
	case err := <-got:
		t.Fatalf("a third thumbnail started while both slots were busy (%v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	s.release()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a freed slot wasn't handed to the waiting thumbnail")
	}
}

package gateway

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/finn-freitag/modelbox/internal/dashboard/apierr"
	"github.com/finn-freitag/modelbox/internal/dashboard/store"
)

// oneNode is a single target with slots (≥ 2) slots.
func oneNode(slots int) []Target {
	return []Target{{Node: &store.Node{ID: "n"}, Priority: 1, Parallel: slots - 1}}
}

func mustAcquire(t *testing.T, q *Queue, key string, slots int) func() {
	t.Helper()
	tk, err := q.Acquire(context.Background(), "d", key, oneNode(slots), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return tk.Release
}

// waitQueued waits until n requests are queued.
func waitQueued(t *testing.T, q *Queue, n int) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if q.Stats("d").Queued == n {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("queued = %d, want %d", q.Stats("d").Queued, n)
}

func TestQueueRoundRobin(t *testing.T) {
	q := NewQueue()
	// A batch caller holds both slots and queues three more requests; an
	// interactive caller arrives last but is served right after the running
	// batch request, then they alternate.
	relBatch, relBatch2 := mustAcquire(t, q, "batch", 2), mustAcquire(t, q, "batch", 2)
	order := make(chan string, 8)
	for i, key := range []string{"batch", "batch", "batch", "user"} {
		go func() {
			tk, err := q.Acquire(context.Background(), "d", key, oneNode(2), 0, 0)
			if err != nil {
				order <- "err"
				return
			}
			order <- key
			time.Sleep(2 * time.Millisecond)
			tk.Release()
		}()
		waitQueued(t, q, i+1)
	}
	relBatch()
	got := []string{<-order, <-order, <-order, <-order}
	relBatch2()
	if got[0] != "user" || got[1] != "batch" {
		t.Fatalf("order %v, want user first", got)
	}
	for i := 0; q.Stats("d").InFlight != 0; i++ {
		if i > 500 {
			t.Fatalf("stats %+v", q.Stats("d"))
		}
		time.Sleep(2 * time.Millisecond)
	}
	if len(q.models) != 0 {
		t.Fatal("idle queue not cleaned up")
	}
}

func TestQueueFairnessWithParallelSlots(t *testing.T) {
	q := NewQueue()
	// 2 slots, both held by batch.
	b1 := mustAcquire(t, q, "batch", 2)
	b2 := mustAcquire(t, q, "batch", 2)
	got := make(chan string, 4)
	for i, k := range []string{"batch", "batch", "user"} {
		go func() {
			if _, err := q.Acquire(context.Background(), "d", k, oneNode(2), 0, 0); err == nil {
				got <- k
			}
		}()
		waitQueued(t, q, i+1)
	}
	b1() // batch still runs 1, user runs 0 → user first
	if k := <-got; k != "user" {
		t.Fatalf("first after release = %s, want user", k)
	}
	b2()
	if k := <-got; k != "batch" {
		t.Fatalf("second = %s, want batch", k)
	}
}

func TestQueueLimits(t *testing.T) {
	q := NewQueue()
	rel := mustAcquire(t, q, "a", 2)
	mustAcquire(t, q, "a", 2)
	go func() { _, _ = q.Acquire(context.Background(), "d", "a", oneNode(2), 1, 0) }()
	waitQueued(t, q, 1)
	_, err := q.Acquire(context.Background(), "d", "b", oneNode(2), 1, 0)
	var ae *apierr.Error
	if !errors.As(err, &ae) || ae.Code != apierr.RateLimited || ae.RetryAfter == 0 {
		t.Fatalf("queue full: %v", err)
	}
	_, err = q.Acquire(context.Background(), "d", "b", oneNode(2), 0, 20*time.Millisecond)
	if !errors.As(err, &ae) || ae.Code != apierr.RateLimited {
		t.Fatalf("timeout: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { _, err := q.Acquire(ctx, "d", "c", oneNode(2), 0, 0); done <- err }()
	waitQueued(t, q, 2)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	waitQueued(t, q, 1)
	rel()
	waitQueued(t, q, 0)
	if s := q.Stats("d"); s.InFlight != 2 {
		t.Fatalf("stats %+v", s)
	}
}

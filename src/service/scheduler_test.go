package service

import (
	"context"
	"errors"
	"runtime"
	"testing"
	"time"
)

func TestResourceSchedulingPolicy(t *testing.T) {
	for _, test := range []struct {
		name                string
		r                   resourceSample
		active, limit, want int
	}{
		{"INDEX_WORKERS", resourceSample{4 << 30, 3 << 30, .1}, 0, 4, 2},
		{"CONVERT_WORKERS", resourceSample{4 << 30, 3 << 30, .1}, 0, 2, 1},
		{"EXTRACT_WORKERS", resourceSample{4 << 30, 3 << 30, .1}, 0, 4, 2},
		{"INDEX_WORKERS", resourceSample{16 << 30, 12 << 30, .1}, 4, 4, 5},
		{"INDEX_WORKERS", resourceSample{16 << 30, 12 << 30, .98}, 4, 4, 4},
		{"INDEX_WORKERS", resourceSample{4 << 30, 200 << 20, .1}, 2, 2, 1},
		{"INDEX_WORKERS", resourceSample{busy: -1}, 0, 4, 2},
	} {
		s := &resourceScheduler{name: test.name, ceiling: 8, limit: test.limit, active: test.active, cost: 256 << 20}
		if got := s.target(test.r); got != test.want {
			t.Errorf("%s sample=%+v: got %d want %d", test.name, test.r, got, test.want)
		}
	}
}

func TestResourceSchedulerAdmissionAndCancellation(t *testing.T) {
	s := &resourceScheduler{limit: 1, ceiling: 1, last: time.Now()}
	if err := s.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	wait := make(chan error, 1)
	go func() { wait <- s.acquire(ctx) }()
	select {
	case err := <-wait:
		t.Fatalf("admitted above limit: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	if err := <-wait; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	s.release()
	if err := s.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.release()
}

func TestResourceSchedulerHonorsManualOverride(t *testing.T) {
	t.Setenv("INDEX_WORKERS", "3")
	s := newResourceScheduler("INDEX_WORKERS", 4, 8)
	if got := s.target(resourceSample{4 << 30, 100 << 20, .99}); got != 3 {
		t.Fatalf("explicit worker count changed: %d", got)
	}
}

func TestDualCoreUsesBothExecutionSlots(t *testing.T) {
	previous := runtime.GOMAXPROCS(2)
	t.Cleanup(func() { runtime.GOMAXPROCS(previous) })
	for _, name := range []string{"EXTRACT_WORKERS", "CONVERT_WORKERS", "INDEX_WORKERS"} {
		t.Setenv(name, "")
		if got := workerCount(name, 16); got != min(2, runtime.NumCPU()) {
			t.Fatalf("%s: lost an execution slot: %d", name, got)
		}
	}
	s := &resourceScheduler{name: "CONVERT_WORKERS", limit: 1, ceiling: 2, cost: 384 << 20, last: time.Now()}
	if got := s.target(resourceSample{4 << 30, 2 << 30, .4}); got != 2 {
		t.Fatalf("reference machine cannot expand conversion: %d", got)
	}
}

func TestResourceSchedulerWakesOnCompletion(t *testing.T) {
	s := &resourceScheduler{limit: 1, ceiling: 1, last: time.Now(), changed: make(chan struct{})}
	if err := s.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	wait := make(chan error, 1)
	go func() { wait <- s.acquire(ctx) }()
	s.release()
	if err := <-wait; err != nil {
		t.Fatalf("completion failed to wake waiter: %v", err)
	}
	s.release()
}

func TestResourceSchedulerZeroValueProbeAndCostDoNotPanic(t *testing.T) {
	s := &resourceScheduler{limit: 2, ceiling: 4, last: time.Now().Add(-5 * time.Second)}
	if err := s.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	s.release()
	if got := s.target(resourceSample{total: 8 << 30, available: 6 << 30, busy: 0.2}); got < 1 {
		t.Fatalf("unexpected target with zero cost: %d", got)
	}
}

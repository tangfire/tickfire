package zone

import (
	"testing"
	"time"
)

// TestSchedulerOnTime: the first Wait sleeps until the deadline and reports
// no rebase and no meaningful lag.
func TestSchedulerOnTime(t *testing.T) {
	s := NewScheduler(10 * time.Millisecond)
	start := time.Now()
	lag, reset := s.Wait()
	elapsed := time.Since(start)
	if reset {
		t.Fatal("on-time schedule must not rebase")
	}
	if lag > time.Millisecond {
		t.Fatalf("lag = %v, want ~0", lag)
	}
	if elapsed < 8*time.Millisecond {
		t.Fatalf("Wait returned after %v, want >= ~one interval", elapsed)
	}
}

// TestSchedulerSmallOverrunCatchesUp: an overrun within the catch-up budget
// advances the deadline by one interval (a single catch-up tick) without
// rebasing or counting a reset.
func TestSchedulerSmallOverrunCatchesUp(t *testing.T) {
	s := NewScheduler(10 * time.Millisecond)
	s.next = time.Now().Add(-5 * time.Millisecond) // 5 ms behind, < 3 intervals
	lag, reset := s.Wait()
	if reset {
		t.Fatal("small overrun must not rebase")
	}
	if lag < 4*time.Millisecond {
		t.Fatalf("lag = %v, want >= ~5ms", lag)
	}
	if count, _ := s.Behind(); count != 0 {
		t.Fatalf("behind count = %d, want 0", count)
	}
	// The deadline moved forward by exactly one interval from the old one
	// (old = now-5ms, so next lands ~5ms ahead).
	now := time.Now()
	if !s.next.After(now) {
		t.Fatalf("next = %v, want in the future", s.next)
	}
	if s.next.After(now.Add(10 * time.Millisecond)) {
		t.Fatalf("next = %v, want <= now+interval", s.next)
	}
}

// TestSchedulerRebasesWhenFarBehind: an overrun beyond MaxCatchUpIntervals
// rebases to now instead of bursting through ticks, and records the lag
// statistics.
func TestSchedulerRebasesWhenFarBehind(t *testing.T) {
	s := NewScheduler(10 * time.Millisecond)
	s.next = time.Now().Add(-100 * time.Millisecond) // 10 intervals behind
	lag, reset := s.Wait()
	if !reset {
		t.Fatal("far overrun must rebase instead of catching up")
	}
	if lag < 90*time.Millisecond {
		t.Fatalf("lag = %v, want >= ~100ms", lag)
	}
	count, maxLag := s.Behind()
	if count != 1 {
		t.Fatalf("behind count = %d, want 1", count)
	}
	if maxLag < 90*time.Millisecond {
		t.Fatalf("maxLag = %v, want >= ~100ms", maxLag)
	}
	// After the rebase the schedule runs on time again.
	if _, reset := s.Wait(); reset {
		t.Fatal("schedule still rebasing after the rebase")
	}
	if count, _ := s.Behind(); count != 1 {
		t.Fatalf("behind count = %d, want stays 1", count)
	}
}

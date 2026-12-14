package zone

import (
	"testing"
	"time"
)

// TestResetTickPercentiles checks that a reset makes percentiles describe
// only the samples observed afterwards, while counters stay cumulative.
func TestResetTickPercentiles(t *testing.T) {
	m := NewMetrics()
	interval := time.Second / 60
	// Warm-up era: one very slow tick.
	m.ObserveTick(500*time.Millisecond, 0, false, interval)
	m.ObserveTick(time.Millisecond, 0, false, interval)
	rep := m.Snapshot(interval)
	if rep.TickP99 < 100*time.Millisecond {
		t.Fatalf("p99 before reset = %v, want the slow sample included", rep.TickP99)
	}
	ticksBefore := rep.Ticks
	overBefore := rep.TicksOverBudget

	m.ResetTickPercentiles()
	rep = m.Snapshot(interval)
	if rep.Ticks != ticksBefore || rep.TicksOverBudget != overBefore {
		t.Fatal("reset must not touch cumulative counters")
	}
	if rep.TickP50 != 0 || rep.TickP99 != 0 || rep.TickMax != 0 {
		t.Fatalf("percentiles after reset = %v/%v/%v, want empty ring",
			rep.TickP50, rep.TickP99, rep.TickMax)
	}

	m.ObserveTick(2*time.Millisecond, 0, false, interval)
	rep = m.Snapshot(interval)
	if rep.TickP99 != 2*time.Millisecond {
		t.Fatalf("p99 after reset = %v, want only the new sample", rep.TickP99)
	}
}

// TestSetTickWindowSizesTheRing checks that a sized window keeps every sample
// of the window (no silent overwrite) and that Snapshot reports the sample
// count the percentiles came from.
func TestSetTickWindow(t *testing.T) {
	m := NewMetrics()
	interval := time.Second / 60
	m.SetTickWindow(200)

	// Fill more samples than the default window would keep, fewer than 200.
	for i := 1; i <= 150; i++ {
		m.ObserveTick(time.Duration(i)*time.Millisecond, 0, false, interval)
	}
	rep := m.Snapshot(interval)
	if rep.TickSamples != 150 {
		t.Fatalf("TickSamples = %d, want 150 (whole window kept)", rep.TickSamples)
	}
	// Exact-sort percentiles over 150 samples: p50 -> index 75 (76th value).
	if got := rep.TickP50; got != 76*time.Millisecond {
		t.Fatalf("p50 = %v, want 76ms (exact sort over all samples)", got)
	}
	if rep.TickMax != 150*time.Millisecond {
		t.Fatalf("max = %v, want 150ms (no overwrite within capacity)", rep.TickMax)
	}

	// Overflow still degrades gracefully to "keep the newest N".
	for i := 151; i <= 260; i++ {
		m.ObserveTick(time.Duration(i)*time.Millisecond, 0, false, interval)
	}
	rep = m.Snapshot(interval)
	if rep.TickSamples != 200 || rep.TickMax != 260*time.Millisecond {
		t.Fatalf("after overflow samples=%d max=%v, want 200/260ms",
			rep.TickSamples, rep.TickMax)
	}

	// n <= 0 restores the default size.
	m.SetTickWindow(0)
	rep = m.Snapshot(interval)
	if rep.TickSamples != 0 {
		t.Fatalf("after restore samples = %d, want 0", rep.TickSamples)
	}
}

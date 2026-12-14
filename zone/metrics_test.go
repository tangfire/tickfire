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

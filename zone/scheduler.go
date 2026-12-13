package zone

import "time"

// Scheduler turns a fixed tick rate into a monotonic deadline loop with a
// bounded catch-up policy (blueprint B3): falling behind is measured, but the
// loop never bursts through many ticks to catch up, which would stall the
// process for a long time after a pause.
type Scheduler struct {
	Interval time.Duration
	// MaxCatchUpIntervals is how far behind schedule the loop may run before
	// the deadline resets to "now" (measured, not caught up).
	MaxCatchUpIntervals int

	next      time.Time
	started   time.Time
	behindCnt uint64
	maxLag    time.Duration
}

// NewScheduler schedules ticks every interval starting now.
func NewScheduler(interval time.Duration) *Scheduler {
	now := time.Now()
	return &Scheduler{
		Interval:            interval,
		MaxCatchUpIntervals: 3,
		started:             now,
		next:                now.Add(interval),
	}
}

// Wait sleeps until the next tick deadline. It reports how late the tick is
// (0 when on time) and whether the deadline was reset instead of catching up.
func (s *Scheduler) Wait() (lag time.Duration, reset bool) {
	now := time.Now()
	deadline := s.next
	if now.After(deadline) {
		lag = now.Sub(deadline)
		// Too far behind: rebase instead of running a burst of ticks.
		if now.Sub(deadline) > s.Interval*time.Duration(s.MaxCatchUpIntervals) {
			s.next = now.Add(s.Interval)
			s.behindCnt++
			if lag > s.maxLag {
				s.maxLag = lag
			}
			return lag, true
		}
	}
	// Sleep until the deadline (if still in the future).
	if now.Before(deadline) {
		time.Sleep(deadline.Sub(now))
	}
	s.next = s.next.Add(s.Interval)
	// If the tick body itself overran, the next deadline is already past; the
	// loop above handles the bounded catch-up on the following Wait.
	if lag > s.maxLag {
		s.maxLag = lag
	}
	return lag, false
}

// Behind returns how many times the schedule was reset and the worst lag seen.
func (s *Scheduler) Behind() (count uint64, maxLag time.Duration) {
	return s.behindCnt, s.maxLag
}

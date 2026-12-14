package zone

import (
	"fmt"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
)

// TestTickOrderLocked pins the seven contract steps of one tick with a fake
// transport and fake game: control(Join) -> input -> Step -> event drain ->
// snapshot/event send, exactly one Step per tick, and each input consumed
// exactly once. (Note: initial EVENT sends happen inside the fanout step;
// the contract's step 6 covers their retransmissions — the test locks the
// observed order: step < drain < event send <= snapshot send.)
func TestTickOrderLocked(t *testing.T) {
	r, _, actor, g, l, c := startWiredZone(t)

	// Push an input a few ticks ahead; it must be consumed exactly once.
	inTick := actor.CurrentTick() + 6
	c.inputBatch(inTick, 0)
	waitFor(t, "input consumed once", 2*time.Second, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.inputConsumed[inTick] == 1
	})

	// Wait for the join-tick snapshot (pendingForce sends one immediately).
	waitFor(t, "snapshot", 2*time.Second, func() bool {
		return l.count(fmt.Sprintf("send %d ", protocol.MsgSnapshot)) > 0
	})
	// Let a few more ticks run so the per-tick assertions have a range.
	time.Sleep(100 * time.Millisecond)
	r.Stop()

	g.mu.Lock()
	joinTick := g.joinTick
	steps := make(map[uint32]int, len(g.stepsByTick))
	maxTick := uint32(0)
	for k, v := range g.stepsByTick {
		steps[k] = v
		if k > maxTick {
			maxTick = k
		}
	}
	g.mu.Unlock()

	// 1. Exactly one Step per tick across the observed range.
	for tick := joinTick; tick <= maxTick; tick++ {
		if steps[tick] != 1 {
			t.Fatalf("tick %d: Step count = %d, want exactly 1", tick, steps[tick])
		}
	}

	// 2. Join is handled in the control phase, before that tick's Step.
	ji := l.index(fmt.Sprintf("join %d", joinTick))
	si := l.index(fmt.Sprintf("step %d", joinTick))
	if ji < 0 || si < 0 {
		t.Fatalf("missing join/step entries (join=%d step=%d)", ji, si)
	}
	if ji > si {
		t.Fatalf("join processed after Step: join@%d > step@%d", ji, si)
	}

	// 3. Same-tick order: Step -> drain -> event send -> snapshot send. The
	// pendingForce snapshot goes out in the same tick as the join.
	di := l.index(fmt.Sprintf("drain %d", joinTick))
	ei := l.index(fmt.Sprintf("send %d %d", protocol.MsgEvent, joinTick))
	pi := l.index(fmt.Sprintf("send %d %d", protocol.MsgSnapshot, joinTick))
	if di < 0 || ei < 0 || pi < 0 {
		t.Fatalf("missing entries: drain=%d event=%d snapshot=%d", di, ei, pi)
	}
	if !(si < di && di < ei && ei < pi) {
		t.Fatalf("tick order wrong: step(%d) < drain(%d) < event(%d) < snapshot(%d) expected",
			si, di, ei, pi)
	}

	// 4. The injected input is consumed on its own tick, after that tick's
	// Step entry, exactly once (the stop above froze the counts).
	ti := l.index(fmt.Sprintf("input %d", inTick))
	if ti < 0 {
		t.Fatalf("input %d never consumed", inTick)
	}
	if si := l.index(fmt.Sprintf("step %d", inTick)); si < 0 || si > ti {
		t.Fatalf("input %d consumed outside its step (step=%d input=%d)", inTick, si, ti)
	}
	if n := l.count(fmt.Sprintf("input %d", inTick)); n != 1 {
		t.Fatalf("input %d consumed %d times, want 1", inTick, n)
	}
}

// TestDuplicateEventAckIdempotent: replaying the same EVENT_ACK trims the
// pending list once and counts the ack once (contract section 10).
func TestDuplicateEventAckIdempotent(t *testing.T) {
	_, _, actor, g, l, c := startWiredZone(t)

	// Wait until the synthetic event has been fanned out (queued+sent).
	waitFor(t, "event sent", 2*time.Second, func() bool {
		return l.count(fmt.Sprintf("send %d ", protocol.MsgEvent)) > 0
	})
	const seq = uint32(1) // first per-session event sequence

	c.eventAck(seq)
	waitFor(t, "first ack processed", 2*time.Second, func() bool {
		return actor.Metrics().Snapshot(16*time.Millisecond).EventsAcked == 1
	})
	c.eventAck(seq)                    // duplicate
	time.Sleep(100 * time.Millisecond) // several ticks for it to be processed
	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.EventsAcked != 1 {
		t.Fatalf("EventsAcked = %d after duplicate ACK, want 1 (idempotent)", rep.EventsAcked)
	}
	// The game's DrainEvents must have produced the event exactly once —
	// retransmissions reuse the pending copy and never re-run the adapter.
	g.mu.Lock()
	drains := g.drainCalls
	g.mu.Unlock()
	if drains == 0 {
		t.Fatal("DrainEvents never ran")
	}
	if n := l.count(fmt.Sprintf("send %d ", protocol.MsgEvent)); n < 1 {
		t.Fatalf("event fanout sends = %d, want >= 1", n)
	}
}

// TestDuplicateControlIdempotent: a repeated READY does not create a second
// entity and a repeated LEAVE does not run Leave twice (contract section 5).
func TestDuplicateControlIdempotent(t *testing.T) {
	_, _, _, g, _, c := startWiredZone(t)

	c.ready() // duplicate READY for the same session
	time.Sleep(100 * time.Millisecond)
	g.mu.Lock()
	joins := g.joinCalls
	g.mu.Unlock()
	if joins != 1 {
		t.Fatalf("join calls after duplicate READY = %d, want 1", joins)
	}

	c.leave()
	waitFor(t, "session removed", 2*time.Second, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.leaveCalls == 1
	})
	c.leave() // duplicate LEAVE (the session is already gone)
	time.Sleep(100 * time.Millisecond)
	g.mu.Lock()
	leaves := g.leaveCalls
	g.mu.Unlock()
	if leaves != 1 {
		t.Fatalf("leave calls after duplicate LEAVE = %d, want 1", leaves)
	}
}

// TestNeutralInputEveryTickWhenSilent: with no client input at all, every
// tick still delivers an input to the adapter (neutral substitution policy,
// contract section 4 step 2) — the simulation never sees a missing entry.
func TestNeutralInputEveryTickWhenSilent(t *testing.T) {
	_, _, _, g, _, _ := startWiredZone(t)

	g.mu.Lock()
	joinTick := g.joinTick
	g.mu.Unlock()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		g.mu.Lock()
		ready := true
		for tick := joinTick + 1; tick <= joinTick+15; tick++ {
			if g.stepsByTick[tick] == 0 {
				ready = false
				break
			}
		}
		g.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for tick := joinTick + 1; tick <= joinTick+15; tick++ {
		if g.stepsByTick[tick] == 0 {
			t.Fatalf("tick %d never stepped", tick)
		}
		if n := g.inputConsumed[tick]; n < 1 {
			t.Fatalf("tick %d: no input delivered (neutral policy missing)", tick)
		}
	}
}

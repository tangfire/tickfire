package zone

import (
	"testing"
	"time"

	"github.com/tangfire/tickfire/transport"
)

func testActor() *Actor {
	// These tests never send; the transport is irrelevant.
	return NewActor(Config{ZoneID: "queue"}, noopGame{}, &transport.UDP{})
}

// TestQueueFullPolicyPerKind: the two queues are bounded and overflow is
// counted per kind — critical (AUTH/READY/LEAVE) never shares the normal
// queue's fate, and nothing is dropped silently (contract section 4).
func TestQueueFullPolicyPerKind(t *testing.T) {
	a := testActor()

	// Critical queue: fill it completely, the next critical push is counted.
	for i := 0; i < CriticalControlQueueSize; i++ {
		a.pushControl(ControlMessage{Kind: CtrlReady})
	}
	a.pushControl(ControlMessage{Kind: CtrlLeave})
	if got := a.m.Snapshot(time.Second).ControlDropsCritical; got != 1 {
		t.Fatalf("critical drops = %d, want 1", got)
	}
	if got := a.m.Snapshot(time.Second).ControlDrops; got != 0 {
		t.Fatalf("normal drops = %d, want 0 (critical overflow must not leak)", got)
	}

	// Normal queue overflow is counted separately.
	b := testActor()
	for i := 0; i < ControlQueueSize; i++ {
		b.pushControl(ControlMessage{Kind: CtrlEventAck})
	}
	b.pushControl(ControlMessage{Kind: CtrlOther})
	if got := b.m.Snapshot(time.Second).ControlDrops; got != 1 {
		t.Fatalf("normal drops = %d, want 1", got)
	}
	if got := b.m.Snapshot(time.Second).ControlDropsCritical; got != 0 {
		t.Fatalf("critical drops = %d, want 0", got)
	}

	// A full normal queue must not block critical admission.
	for i := 0; i < ControlQueueSize; i++ {
		b.pushControl(ControlMessage{Kind: CtrlEventAck})
	}
	b.pushControl(ControlMessage{Kind: CtrlAuth}) // room in criticalCh
	if got := b.m.Snapshot(time.Second).ControlDropsCritical; got != 0 {
		t.Fatalf("critical drops with full normal queue = %d, want 0", got)
	}
}

// TestDrainPrefersCritical: a backlog of normal control cannot starve the
// critical queue — it is drained first within the per-tick budget.
func TestDrainPrefersCritical(t *testing.T) {
	a := testActor()
	for i := 0; i < 3; i++ {
		a.pushControl(ControlMessage{Kind: CtrlReady})
	}
	normal := ControlDrainMax + 50
	for i := 0; i < normal; i++ {
		a.pushControl(ControlMessage{Kind: CtrlEventAck})
	}
	a.drainControl(1)
	if got := len(a.criticalCh); got != 0 {
		t.Fatalf("critical queue after drain = %d, want 0 (drained first)", got)
	}
	// Budget: ControlDrainMax total;3 went to critical, so ControlDrainMax-3
	// normal messages were consumed.
	want := normal - (ControlDrainMax - 3)
	if got := len(a.controlCh); got != want {
		t.Fatalf("normal queue after drain = %d, want %d", got, want)
	}
}

// TestDroppedReadyFallsBackToLoadingTimeout: the defined fallback when a
// READY is lost to a full queue — the session stays Authenticated (never a
// half-created InWorld entity) and the loading kick removes it.
func TestDroppedReadyFallsBackToLoadingTimeout(t *testing.T) {
	a := testActor()
	a.sessions[1] = &Session{ID: 1, State: StateAuthenticated, JoinedTick: 1,
		Addr: transport.UDPAddr{}}

	// The client stays alive (pings keep LastHeard fresh) but its READY was
	// lost to the full queue: before the loading timeout it must still wait.
	a.sessions[1].LastHeard.Store(100)
	a.housekeeping(100)
	if _, ok := a.sessions[1]; !ok {
		t.Fatal("session removed before the loading timeout")
	}
	if a.sessions[1].State != StateAuthenticated {
		t.Fatal("session must never be half-created InWorld without READY")
	}

	// Past the loading timeout the fallback kicks it and counts the kick
	// (LastHeard still fresh, so this is the loading branch, not silence).
	afterLoad := uint32(1 + LoadingTimeoutTicks + 1) // strict > in housekeeping
	a.sessions[1].LastHeard.Store(afterLoad)
	a.housekeeping(afterLoad)
	if _, ok := a.sessions[1]; ok {
		t.Fatal("session leaked past the loading timeout")
	}
	if got := a.m.Snapshot(time.Second).KickLoading; got != 1 {
		t.Fatalf("KickLoading = %d, want 1", got)
	}
}

// TestBacklogDoesNotInflateDropCounter: a queue that is merely deep (but not
// overflowing) must not count drops — only actual lost messages do.
func TestBacklogDoesNotInflateDropCounter(t *testing.T) {
	a := testActor()
	for i := 0; i < ControlQueueSize*3/4; i++ {
		a.pushControl(ControlMessage{Kind: CtrlEventAck})
	}
	a.drainControl(1)
	rep := a.m.Snapshot(time.Second)
	if rep.ControlDrops != 0 || rep.ControlDropsCritical != 0 {
		t.Fatalf("drops = %d/%d with no overflow, want 0/0",
			rep.ControlDrops, rep.ControlDropsCritical)
	}
}

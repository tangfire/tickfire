package zone

import (
	"math"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
)

// newAckHarness builds an Actor without starting its goroutines so tests can
// seed sessions and drive the ack/event paths deterministically (no race:
// everything runs on the test goroutine).
func newAckHarness(t *testing.T) (*Actor, *fakeGame, *fakeTransport) {
	t.Helper()
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	actor := NewActor(Config{ZoneID: "ack", Verifier: acceptVerifier{}, Metrics: NewMetrics()}, g, tx)
	tx.nowTick = actor.CurrentTick
	return actor, g, tx
}

func injectEventAck(actor *Actor, sessionID uint64, seq uint32) {
	payload, err := protocol.EncodeEventAck(protocol.Header{SessionID: sessionID},
		protocol.EventAck{Seq: seq})
	if err != nil {
		panic(err)
	}
	actor.handleEventAck(ControlMessage{
		Kind: CtrlEventAck, Header: protocol.Header{SessionID: sessionID}, Payload: payload,
	})
}

func pendingSeqs(s *Session) []uint32 {
	out := make([]uint32, 0, len(s.pendingEvts))
	for _, p := range s.pendingEvts {
		out = append(out, p.ev.Seq)
	}
	return out
}

// TestEventAckOutOfOrderDoesNotDropEarlier is the P0 ack regression: an ack
// for seq2 must NOT confirm seq1 (the old cumulative reading deleted every
// seq <= acked, and the pending set feeds retransmits, so the overtaken
// event was lost forever). Duplicates, stale acks and impossible future
// acks must be no-ops.
func TestEventAckOutOfOrderDoesNotDropEarlier(t *testing.T) {
	actor, _, _ := newAckHarness(t)
	s := &Session{ID: 42, State: StateInWorld, EntityID: 7, nextEventSeq: 3}
	s.pendingEvts = []pendingEvent{
		{ev: protocol.Event{Seq: 1, Kind: protocol.EventHit, Target: 9}, sentTick: 1, sends: 1},
		{ev: protocol.Event{Seq: 2, Kind: protocol.EventHit, Target: 9}, sentTick: 1, sends: 1},
		{ev: protocol.Event{Seq: 3, Kind: protocol.EventDeath, Target: 9}, sentTick: 1, sends: 1},
	}
	actor.sessions[42] = s

	// The client saw seq2 first (UDP reorder) and acked it.
	injectEventAck(actor, 42, 2)
	if got, want := pendingSeqs(s), []uint32{1, 3}; len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("after ack(2): pending = %v, want %v (seq1 must survive)", got, want)
	}
	// Duplicate ack of the same seq: idempotent, no metric double-count.
	injectEventAck(actor, 42, 2)
	if got := pendingSeqs(s); len(got) != 2 {
		t.Fatalf("after duplicate ack(2): pending = %v", got)
	}
	// An ack for a seq this session never generated is ignored (the old
	// code clamped it and deleted everything below).
	injectEventAck(actor, 42, 99)
	if got := pendingSeqs(s); len(got) != 2 {
		t.Fatalf("after future ack(99): pending = %v, want unchanged", got)
	}
	// seq0 means "no ack yet" on the wire: ignored.
	injectEventAck(actor, 42, 0)
	if got := pendingSeqs(s); len(got) != 2 {
		t.Fatalf("after ack(0): pending = %v, want unchanged", got)
	}
	// The late seq1 ack finally arrives: only seq1 is removed.
	injectEventAck(actor, 42, 1)
	if got := pendingSeqs(s); len(got) != 1 || got[0] != 3 {
		t.Fatalf("after ack(1): pending = %v, want [3]", got)
	}
	injectEventAck(actor, 42, 3)
	if got := pendingSeqs(s); len(got) != 0 {
		t.Fatalf("after ack(3): pending = %v, want empty", got)
	}
	// Stale re-ack after everything cleared: still a no-op.
	injectEventAck(actor, 42, 1)
	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.EventsAcked != 3 {
		t.Fatalf("EventsAcked = %d, want 3 (one per distinct seq)", rep.EventsAcked)
	}
	// Retransmissions must only ever be served from what is still pending:
	// nothing was dropped while unacked, so the count matches the survivors.
	if got := pendingSeqs(s); len(got) != 0 {
		t.Fatalf("pending = %v after all acks", got)
	}
}

// TestEventAckSeqWraparound: per-event acks are exact-match, so uint32
// sequence wraparound cannot confuse them — including the seq0 skip when
// the generator wraps.
func TestEventAckSeqWraparound(t *testing.T) {
	actor, g, _ := newAckHarness(t)
	s := &Session{ID: 7, State: StateInWorld, EntityID: 7,
		nextEventSeq: math.MaxUint32}
	s.pendingEvts = []pendingEvent{
		{ev: protocol.Event{Seq: math.MaxUint32 - 1, Kind: protocol.EventHit}, sentTick: 1, sends: 1},
		{ev: protocol.Event{Seq: math.MaxUint32, Kind: protocol.EventHit}, sentTick: 1, sends: 1},
	}
	actor.sessions[7] = s

	// Across the wrap the acks arrive "backwards": newer first.
	injectEventAck(actor, 7, math.MaxUint32)
	if got := pendingSeqs(s); len(got) != 1 || got[0] != math.MaxUint32-1 {
		t.Fatalf("pending = %x, want [%x]", got, math.MaxUint32-1)
	}
	injectEventAck(actor, 7, math.MaxUint32-1)
	if got := pendingSeqs(s); len(got) != 0 {
		t.Fatalf("pending = %x, want empty", got)
	}
	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.EventsAcked != 2 {
		t.Fatalf("EventsAcked = %d, want 2", rep.EventsAcked)
	}

	// The generator wraps past seq0: the next assigned seq must be1 (seq0
	// is reserved for "no ack" and must never reach a pending set).
	s.nextEventSeq = math.MaxUint32
	g.emitNext = true
	actor.fanoutEvents(actor.CurrentTick())
	if len(s.pendingEvts) != 1 {
		t.Fatalf("pending = %d after fanout, want 1", len(s.pendingEvts))
	}
	if got := s.pendingEvts[0].ev.Seq; got != 1 {
		t.Fatalf("wrapped seq = %d, want 1 (skip seq0)", got)
	}
	// And that wrapped seq is individually ackable.
	injectEventAck(actor, 7, 1)
	if got := pendingSeqs(s); len(got) != 0 {
		t.Fatalf("pending = %v after ack of wrapped seq", got)
	}
}

// TestEventAckLossRetransmitsUntilAcked: with the ack lost, the server
// retransmits from the pending set; once the (per-event) ack arrives, the
// retransmissions stop. This is the delivery side of the reorder fix —
// nothing is removed until its own seq is named.
func TestEventAckLossRetransmitsUntilAcked(t *testing.T) {
	_, _, actor, g, l, c := startWiredZone(t)

	// The synthetic spawn event has been fanned out (seq1).
	waitFor(t, "event sent", 2*time.Second, func() bool {
		return l.count("send 18 ") > 0
	})
	base := l.count("send 18 ")

	// No ack: retransmit after EventRetransmitTicks (6 ticks ~100 ms).
	waitFor(t, "retransmit without ack", 2*time.Second, func() bool {
		return l.count("send 18 ") > base
	})

	// The ack finally arrives (possibly itself duplicated by the network).
	c.eventAck(1)
	c.eventAck(1)
	waitFor(t, "ack processed", 2*time.Second, func() bool {
		return actor.Metrics().Snapshot(16*time.Millisecond).EventsAcked == 1
	})

	// From now on the event must leave the retransmission rotation.
	stable := l.count("send 18 ")
	time.Sleep(300 * time.Millisecond) // several retransmit windows
	if got := l.count("send 18 "); got != stable {
		t.Fatalf("event sends grew %d -> %d after ack", stable, got)
	}
	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.EventsAcked != 1 {
		t.Fatalf("EventsAcked = %d after duplicate acks, want 1", rep.EventsAcked)
	}
	g.mu.Lock()
	drains := g.drainCalls
	g.mu.Unlock()
	if drains == 0 {
		t.Fatal("DrainEvents never ran")
	}
}

// TestEventAckAcrossSeqWrapInFlight is the M6-1C §3 repro: an event
// generated just before the uint32 wrap is still in flight when the
// generator has already wrapped and emitted seq1 — pending is then
// [MaxUint32,1] with nextEventSeq=1. The old `ack.Seq > nextEventSeq`
// guard rejected ACK(MaxUint32) ("a sequence this session never
// generated") and the event rotated on the retransmit path until it
// dropped; exact pending matching must remove exactly the named seq.
func TestEventAckAcrossSeqWrapInFlight(t *testing.T) {
	actor, _, _ := newAckHarness(t)
	s := &Session{ID: 9, State: StateInWorld, EntityID: 9, nextEventSeq: 1}
	s.pendingEvts = []pendingEvent{
		{ev: protocol.Event{Seq: math.MaxUint32, Kind: protocol.EventSpawn, Target: 5}, sentTick: 1, sends: 3},
		{ev: protocol.Event{Seq: 1, Kind: protocol.EventSpawn, Target: 6}, sentTick: 2, sends: 1},
	}
	actor.sessions[9] = s

	// The pre-wrap event's ack finally lands after the wrap.
	injectEventAck(actor, 9, math.MaxUint32)
	if got := pendingSeqs(s); len(got) != 1 || got[0] != 1 {
		t.Fatalf("pending = %v, want [1] (wrapped in-flight seq must be removable)", got)
	}
	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.EventsAcked != 1 {
		t.Fatalf("EventsAcked = %d, want 1", rep.EventsAcked)
	}
	// The post-wrap seq acks normally; a duplicate stays a counter no-op.
	injectEventAck(actor, 9, 1)
	injectEventAck(actor, 9, 1)
	if got := pendingSeqs(s); len(got) != 0 {
		t.Fatalf("pending = %v after ack(1) twice", got)
	}
	rep = actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.EventsAcked != 2 {
		t.Fatalf("EventsAcked = %d, want 2 (duplicate ack must not double-count)", rep.EventsAcked)
	}
	// An unknown seq still changes nothing (exact-match contract).
	s.pendingEvts = []pendingEvent{
		{ev: protocol.Event{Seq: 7, Kind: protocol.EventHit}, sentTick: 1, sends: 1},
	}
	injectEventAck(actor, 9, 42)
	if got := pendingSeqs(s); len(got) != 1 || got[0] != 7 {
		t.Fatalf("pending = %v, want [7] after unknown ack(42)", got)
	}
}

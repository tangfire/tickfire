package zone

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
)

// joinRosterGame wraps fakeGame with the optional JoinEvents capability: a
// constant late-join roster handed to every joiner. The fakeGame default
// broadcast (emitNext synthetic spawn) keeps running, so tests can tell the
// targeted roster apart from broadcast traffic.
type joinRosterGame struct {
	*fakeGame
	mu     sync.Mutex
	roster []protocol.Event
	calls  int
}

func (g *joinRosterGame) JoinEvents(tick uint32, who Identity, entity EntityID) []protocol.Event {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls++
	out := make([]protocol.Event, len(g.roster))
	copy(out, g.roster)
	return out
}

// sessionFromWelcomes returns the session ids of every WELCOME sent so far.
func sessionFromWelcomes(t *testing.T, l *orderLog) []uint64 {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []uint64
	for _, e := range l.entries {
		var typ, sess, sendTick uint64
		if n, _ := fmt.Sscanf(e, "send %d %d %d", &typ, &sess, &sendTick); n == 3 &&
			uint8(typ) == protocol.MsgWelcome {
			out = append(out, sess)
		}
	}
	return out
}

// eventsFor decodes every MsgEvent the transport sent to one session,
// including retransmissions (raw captures every datagram).
func eventsFor(t *testing.T, tx *fakeTransport, sess uint64) []protocol.Event {
	t.Helper()
	tx.mu.Lock()
	defer tx.mu.Unlock()
	var out []protocol.Event
	for _, raw := range tx.raw {
		hdr, err := protocol.DecodeHeader(raw)
		if err != nil || hdr.Type != protocol.MsgEvent || hdr.SessionID != sess {
			continue
		}
		if _, ev, err := protocol.DecodeEvent(raw); err == nil {
			out = append(out, ev)
		}
	}
	return out
}

// distinctSeqs returns the set of sequence numbers seen for a session.
func distinctSeqs(evs []protocol.Event) map[uint32]bool {
	m := map[uint32]bool{}
	for _, e := range evs {
		m[e.Seq] = true
	}
	return m
}

// handshakeClient runs AUTH -> WELCOME -> READY for one more client and
// returns it with its session id. completeHandshake only handles the FIRST
// client: its WELCOME wait is satisfied by any earlier welcome, so a second
// call would read the first client's session.
func handshakeClient(t *testing.T, tx *fakeTransport, l *orderLog,
	g *fakeGame, wantJoins int) (*wireClient, uint64) {
	t.Helper()
	c := &wireClient{t: t, f: tx}
	before := len(sessionFromWelcomes(t, l))
	c.auth(fmt.Sprintf("dev:client-%d", wantJoins))
	waitFor(t, "new WELCOME", 2*time.Second, func() bool {
		return len(sessionFromWelcomes(t, l)) > before
	})
	ws := sessionFromWelcomes(t, l)
	c.session = ws[len(ws)-1]
	c.ready()
	waitFor(t, "JOIN", 2*time.Second, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.joinCalls == wantJoins
	})
	return c, c.session
}

// TestJoinEventsTargetedDelivery is the M6-1C §1.3 framework half: with the
// optional JoinEvents capability the actor delivers the late-join roster to
// the JOINING session only — through the same sequencing, retransmission and
// ack path as broadcast events — while DrainEvents broadcasts still reach
// every in-world session exactly once. Before the capability, games had to
// broadcast their whole roster on every join (the O(N²) re-broadcast bug the
// Eldmark latejoin test pins at the game level).
func TestJoinEventsTargetedDelivery(t *testing.T) {
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := &joinRosterGame{
		fakeGame: newFakeGame(l),
		roster: []protocol.Event{
			{Kind: protocol.EventSpawn, Target: 50, Tick: 7},
			{Kind: protocol.EventSpawn, Target: 51, Tick: 8},
		},
	}
	actor := NewActor(Config{ZoneID: "joinroster", Verifier: acceptVerifier{}}, g, tx)
	tx.nowTick = actor.CurrentTick
	r := Start(tx, actor)
	t.Cleanup(r.Stop)

	// --- A joins: roster (targeted) + the fake's synthetic broadcast ---
	a, sessA := handshakeClient(t, tx, l, g.fakeGame, 1)
	waitFor(t, "A roster+broadcast delivered", 2*time.Second, func() bool {
		return len(distinctSeqs(eventsFor(t, tx, sessA))) >= 3
	})
	seqsA := distinctSeqs(eventsFor(t, tx, sessA))
	if len(seqsA) != 3 {
		t.Fatalf("A distinct seqs = %d, want 3 (2 roster + 1 broadcast), got %v",
			len(seqsA), seqsA)
	}
	// A acks everything so its retransmits cannot pollute later counts.
	for _, e := range eventsFor(t, tx, sessA) {
		a.eventAck(e.Seq)
	}
	waitFor(t, "A acks applied", 2*time.Second, func() bool {
		rep := actor.Metrics().Snapshot(16 * time.Millisecond)
		return rep.EventsAcked >= 3
	})
	sendsA := l.count(fmt.Sprintf("send %d %d ", protocol.MsgEvent, sessA))

	// --- B joins: its roster must arrive ONLY at B ---
	b, sessB := handshakeClient(t, tx, l, g.fakeGame, 2)
	if sessB == sessA {
		t.Fatalf("B reused A's session %d", sessA)
	}
	waitFor(t, "B roster+broadcast delivered", 2*time.Second, func() bool {
		return len(distinctSeqs(eventsFor(t, tx, sessB))) >= 3
	})

	// B's roster is complete: both roster spawns plus the broadcast.
	evsB := eventsFor(t, tx, sessB)
	seqsB := distinctSeqs(evsB)
	if len(seqsB) != 3 {
		t.Fatalf("B distinct seqs = %d, want 3 (2 roster + 1 broadcast), got %v",
			len(seqsB), seqsB)
	}
	seen := map[uint16]bool{}
	for _, e := range evsB {
		seen[e.Target] = true
	}
	for _, want := range []uint16{50, 51, 1} {
		if !seen[want] {
			t.Errorf("B never received event target %d (roster/broadcast incomplete): %v", want, seen)
		}
	}
	// B's roster events carry B's OWN seqs (1,2) — contiguity with the
	// subsequent broadcast (3) proves the shared sequencing path.
	if len(seqsB) == 3 {
		for s := uint32(1); s <= 3; s++ {
			if !seqsB[s] {
				t.Errorf("B missing seq %d (roster must share the session's sequencing): %v", s, seqsB)
			}
		}
	}

	// THE key assertion: A's roster did NOT grow when B joined — only the
	// broadcast (+1) reached it, never B's targeted roster.
	sendsANow := l.count(fmt.Sprintf("send %d %d ", protocol.MsgEvent, sessA))
	if sendsANow > sendsA+2 {
		// +1 broadcast, +1 slack for an in-window retransmit of an
		// as-yet-unacked packet; a re-broadcast roster would add +2 here.
		t.Errorf("A event sends grew %d -> %d after B joined (roster leaked to an old session)",
			sendsA, sendsANow)
	}
	seqsAAfter := distinctSeqs(eventsFor(t, tx, sessA))
	if len(seqsAAfter) != len(seqsA)+1 {
		t.Errorf("A distinct seqs %d -> %d after B joined, want +1 (the broadcast only)",
			len(seqsA), len(seqsAAfter))
	}

	// Retransmission covers the targeted roster like any reliable event:
	// B does not ack, so its unacked roster re-sends after
	// EventRetransmitTicks; once acked, the rotation stops.
	baseB := l.count(fmt.Sprintf("send %d %d ", protocol.MsgEvent, sessB))
	waitFor(t, "B roster retransmit without ack", 2*time.Second, func() bool {
		return l.count(fmt.Sprintf("send %d %d ", protocol.MsgEvent, sessB)) > baseB
	})
	for _, e := range eventsFor(t, tx, sessB) {
		b.eventAck(e.Seq)
	}
	time.Sleep(100 * time.Millisecond) // let the acks reach the actor
	stableB := l.count(fmt.Sprintf("send %d %d ", protocol.MsgEvent, sessB))
	time.Sleep(300 * time.Millisecond) // several retransmit windows
	if got := l.count(fmt.Sprintf("send %d %d ", protocol.MsgEvent, sessB)); got != stableB {
		t.Fatalf("B event sends grew %d -> %d after ack", stableB, got)
	}
	if g.calls != 2 {
		t.Fatalf("JoinEvents calls = %d, want 2 (once per join)", g.calls)
	}
	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.EventsSent == 0 || rep.EventsAcked == 0 {
		t.Fatalf("metrics: EventsSent=%d EventsAcked=%d, want both >0",
			rep.EventsSent, rep.EventsAcked)
	}
}

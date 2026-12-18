package zone

import (
	"net"
	"testing"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

// M6-2A §1.6: the recipient's own SPAWN must carry SpawnFlagSelf so the
// client stops inferring "mine" from display-name equality (two accounts
// may share a name). The framework knows which entity a session owns —
// the game only broadcasts bodies — so the marker is set per recipient
// where the event is enqueued. Red against v0.5.0: the flag never gets
// set (evidence in eldmark test-results/m6-2a/spawn_self_flag_red.txt).

// authReady runs AUTH + READY for one synthetic peer and returns its
// session (distinct source addresses, so no idempotent-handshake clash).
func authReady(t *testing.T, a *Actor, ip string) *Session {
	t.Helper()
	from := transport.UDPAddr{A: &net.UDPAddr{IP: net.ParseIP(ip), Port: 4000}}
	payload, err := protocol.EncodeAuth(protocol.Header{
		Magic: protocol.Magic, Version: protocol.Version, Type: protocol.MsgAuth,
	}, protocol.Auth{Ticket: []byte("dev:" + ip), ClientNonce: 1})
	if err != nil {
		t.Fatal(err)
	}
	a.handleAuth(ControlMessage{Kind: CtrlAuth, From: from, Payload: payload}, 10)
	s := a.sessions[a.byAddr[from.String()]]
	if s == nil {
		t.Fatalf("no session for %s", ip)
	}
	a.handleReady(s.ID, 11)
	return s
}

// eventsForSession decodes every EVENT datagram sent to one session.
func eventsForSession(t *testing.T, tx *fakeTransport, sessionID uint64) []protocol.Event {
	t.Helper()
	var out []protocol.Event
	tx.mu.Lock()
	defer tx.mu.Unlock()
	for _, raw := range tx.raw {
		hdr, err := protocol.DecodeHeader(raw)
		if err != nil || hdr.Type != protocol.MsgEvent || hdr.SessionID != sessionID {
			continue
		}
		_, ev, err := protocol.DecodeEvent(raw)
		if err != nil {
			t.Fatalf("decode event: %v", err)
		}
		out = append(out, ev)
	}
	return out
}

func TestSpawnFlagSelfMarksTheRecipientsOwnSpawn(t *testing.T) {
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	a := NewActor(Config{ZoneID: "selfflag", Verifier: acceptVerifier{}}, g, tx)

	s1 := authReady(t, a, "10.9.0.1")
	s2 := authReady(t, a, "10.9.0.2")

	// One broadcast body: the SPAWN of session1's own entity, fanned out to
	// both sessions exactly like the game's DrainEvents output.
	ev := protocol.Event{
		Kind: protocol.EventSpawn, Target: uint16(s1.EntityID),
		Name: "A", MaxHealth: 100,
	}
	a.enqueueEvent(s1, ev, 20)
	a.enqueueEvent(s2, ev, 20)

	own := eventsForSession(t, tx, s1.ID)
	if len(own) == 0 {
		t.Fatal("the owning session received no event")
	}
	if own[0].Flags&protocol.SpawnFlagSelf == 0 {
		t.Fatalf("own spawn flags = %#x, want SpawnFlagSelf set", own[0].Flags)
	}

	other := eventsForSession(t, tx, s2.ID)
	if len(other) == 0 {
		t.Fatal("the other session received no event")
	}
	if other[0].Flags&protocol.SpawnFlagSelf != 0 {
		t.Fatalf("another session's copy carries the self flag: %#x", other[0].Flags)
	}
	// The two copies are per-session objects: each session's sequence
	// counter is independent (both start at1), and only the owning copy
	// differs — the flags above prove the copies were tailored.
	if own[0].Target != other[0].Target {
		t.Fatal("copies must describe the same body")
	}
}

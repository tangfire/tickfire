package zone

import (
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

type endCall struct {
	who    Identity
	entity EntityID
	reason uint8
	tick   uint32
}

// fakePersistence records lifecycle notifications. These tests drive the
// actor's handlers directly (single goroutine), so a plain slice suffices.
type fakePersistence struct {
	starts []Identity
	ends   []endCall
}

func (f *fakePersistence) OnSessionStart(who Identity, entity EntityID, tick uint32) {
	f.starts = append(f.starts, who)
}

func (f *fakePersistence) OnSessionEnd(who Identity, entity EntityID, reason uint8, tick uint32) {
	f.ends = append(f.ends, endCall{who: who, entity: entity, reason: reason, tick: tick})
}

// newHookActor wires a non-running actor with the fake persistence hook.
func newHookActor(t *testing.T, p PersistenceHook) (*Actor, *fakeGame) {
	t.Helper()
	l := &orderLog{}
	g := newFakeGame(l)
	a := NewActor(Config{
		ZoneID: "hooks", Verifier: acceptVerifier{}, Persistence: p,
	}, g, newFakeTransport(l))
	return a, g
}

// authedSession inserts a StateAuthenticated session as handleAuth would.
func authedSession(a *Actor, id uint64, ticket string, tick uint32) *Session {
	who, _, _ := acceptVerifier{}.Verify(ticket, time.Now())
	s := &Session{
		ID: id, Addr: transport.UDPAddr{}, Identity: who,
		State: StateAuthenticated, JoinedTick: tick,
	}
	s.LastHeard.Store(tick)
	a.sessions[id] = s
	return s
}

// TestPersistenceHookLifecycle: READY notifies OnSessionStart exactly once;
// a real teardown notifies OnSessionEnd with the despawn reason before the
// game's Leave; sessions that never joined notify nothing; a repeated
// teardown is a no-op.
func TestPersistenceHookLifecycle(t *testing.T) {
	p := &fakePersistence{}
	a, g := newHookActor(t, p)

	// Authenticated-only session: leave tears down without any notification.
	authedSession(a, 1, "dev:Ana", 10)
	a.handleLeave(1, 11)
	if len(p.starts) != 0 || len(p.ends) != 0 {
		t.Fatalf("never-joined session notified: %+v %+v", p.starts, p.ends)
	}

	// READY creates the entity and notifies start.
	authedSession(a, 2, "dev:Ana", 20)
	a.handleReady(2, 20)
	if len(p.starts) != 1 || len(p.ends) != 0 {
		t.Fatalf("after READY: starts=%d ends=%d, want 1/0", len(p.starts), len(p.ends))
	}
	s := a.sessions[2]
	if s == nil || s.State != StateInWorld {
		t.Fatalf("session state = %+v, want InWorld", s)
	}

	// Client leave: one end with the leave reason, then idempotent.
	a.handleLeave(2, 21)
	a.handleLeave(2, 22)
	if len(p.ends) != 1 {
		t.Fatalf("ends = %d, want exactly 1", len(p.ends))
	}
	end := p.ends[0]
	if end.reason != protocol.DespawnLeave || end.entity != s.EntityID || end.tick != 21 {
		t.Fatalf("end = %+v, want entity %d reason %d tick 21", end, s.EntityID, protocol.DespawnLeave)
	}
	if end.who.CharacterName != "dev:Ana" {
		t.Fatalf("end identity = %+v", end.who)
	}
	if g.leaveCalls != 1 {
		t.Fatalf("game.Leave calls = %d, want 1", g.leaveCalls)
	}

	// Kick path also notifies, with the kick reason.
	authedSession(a, 3, "dev:Boris", 30)
	a.handleReady(3, 30)
	a.removeSession(a.sessions[3], 31, protocol.DespawnKick, "timeout")
	if len(p.ends) != 2 || p.ends[1].reason != protocol.DespawnKick {
		t.Fatalf("kick end = %+v, want a DespawnKick entry", p.ends)
	}
}

// TestStaticAllocator: empty config refuses; an explicit listed ZoneID wins;
// otherwise the character hash-picks deterministically from the list.
func TestStaticAllocator(t *testing.T) {
	if _, ok := (StaticAllocator{}).ZoneFor(Identity{CharacterID: "c"}); ok {
		t.Fatal("empty zone list must refuse")
	}
	a := StaticAllocator{Zones: []string{"z1", "z2", "z3"}}
	if z, ok := a.ZoneFor(Identity{ZoneID: "z2", CharacterID: "c1"}); !ok || z != "z2" {
		t.Fatalf("explicit zone = (%q,%v), want (z2,true)", z, ok)
	}
	// Unlisted explicit zone falls back to the hash pick.
	z, ok := a.ZoneFor(Identity{ZoneID: "nope", CharacterID: "c1"})
	if !ok || (z != "z1" && z != "z2" && z != "z3") {
		t.Fatalf("fallback = (%q,%v), want a listed zone", z, ok)
	}
	// Same character, same zone, across calls (deterministic spread).
	first, ok := a.ZoneFor(Identity{CharacterID: "hero"})
	if !ok {
		t.Fatal("hash pick refused")
	}
	for i := 0; i < 3; i++ {
		again, _ := a.ZoneFor(Identity{CharacterID: "hero"})
		if again != first {
			t.Fatalf("unstable pick: %q vs %q", again, first)
		}
	}
}

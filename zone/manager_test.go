package zone

import (
	"fmt"
	"testing"
	"time"
)

// TestManagerStartStopZones: the registry starts unique zones on their own
// transports, looks them up, and StopZone/StopAll join the runners and
// release everything.
func TestManagerStartStopZones(t *testing.T) {
	m := NewManager(nil)

	l1, l2 := &orderLog{}, &orderLog{}
	tx1, tx2 := newFakeTransport(l1), newFakeTransport(l2)
	h1, err := m.StartZone("alpha", Config{Verifier: acceptVerifier{}}, newFakeGame(l1), tx1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartZone("beta", Config{Verifier: acceptVerifier{}}, newFakeGame(l2), tx2); err != nil {
		t.Fatal(err)
	}
	// Duplicate and empty ids are rejected.
	if _, err := m.StartZone("alpha", Config{}, newFakeGame(l1), newFakeTransport(l1)); err == nil {
		t.Fatal("duplicate zone id must fail")
	}
	if _, err := m.StartZone("", Config{}, newFakeGame(l1), newFakeTransport(l1)); err == nil {
		t.Fatal("empty zone id must fail")
	}
	ids := m.ZoneIDs()
	if len(ids) != 2 || ids[0] != "alpha" || ids[1] != "beta" {
		t.Fatalf("ZoneIDs = %v, want [alpha beta]", ids)
	}
	if m.Zone("beta") == nil || m.Zone("missing") != nil {
		t.Fatal("Zone lookup wrong")
	}

	// StopZone joins the runner (Done closed) and releases the registry.
	if err := m.StopZone("alpha"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-h1.Actor.Done():
	case <-time.After(time.Second):
		t.Fatal("zone goroutines not stopped by StopZone")
	}
	select {
	case <-tx1.closed:
	default:
		t.Fatal("transport not closed by StopZone")
	}
	if err := m.StopZone("alpha"); err == nil {
		t.Fatal("second StopZone must report not-found")
	}

	// StopAll is idempotent and empties the manager.
	m.StopAll()
	m.StopAll()
	if len(m.ZoneIDs()) != 0 {
		t.Fatalf("ZoneIDs after StopAll = %v, want empty", m.ZoneIDs())
	}
	select {
	case <-tx2.closed:
	default:
		t.Fatal("StopAll did not close the second transport")
	}
}

// TestDrainZoneRejectsNewJoins: during a drain new AUTHs get an explicit
// RejectFull("zone draining"), in-world sessions may still leave, and the
// zone stops and leaves the registry afterwards.
func TestDrainZoneRejectsNewJoins(t *testing.T) {
	m := NewManager(nil)
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	h, err := m.StartZone("drainme", Config{Verifier: acceptVerifier{}}, g, tx)
	if err != nil {
		t.Fatal(err)
	}

	c := &wireClient{t: t, f: tx}
	completeHandshake(t, tx, l, c, g, 1)

	drained := make(chan error, 1)
	go func() { drained <- m.DrainZone("drainme", 3*time.Second) }()

	// A newcomer must be rejected while draining.
	waitFor(t, "drain flag", 2*time.Second, func() bool { return h.Actor.Draining() })
	late := &wireClient{t: t, f: tx}
	late.auth("dev:Late")
	waitFor(t, "reject for late joiner", 2*time.Second, func() bool {
		return l.count("send 3 ") > 0 // MsgReject = 3
	})

	// The existing session leaves; the drain then completes and stops.
	c.leave()
	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("DrainZone: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("DrainZone did not return after the session left")
	}
	select {
	case <-h.Actor.Done():
	case <-time.After(time.Second):
		t.Fatal("drained zone runner not stopped")
	}
	if m.Zone("drainme") != nil {
		t.Fatal("drained zone still in the registry")
	}
}

// TestDrainZoneTimeoutStopsWithSessionsInside: a client that never leaves
// cannot block the drain forever — the timeout forces the stop.
func TestDrainZoneTimeoutStopsWithSessionsInside(t *testing.T) {
	m := NewManager(nil)
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	h, err := m.StartZone("stuck", Config{Verifier: acceptVerifier{}}, g, tx)
	if err != nil {
		t.Fatal(err)
	}
	c := &wireClient{t: t, f: tx}
	completeHandshake(t, tx, l, c, g, 1)

	start := time.Now()
	if err := m.DrainZone("stuck", 300*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed < 250*time.Millisecond {
		t.Fatalf("drain returned in %v, timeout not honored", elapsed)
	}
	select {
	case <-h.Actor.Done():
	case <-time.After(time.Second):
		t.Fatal("runner not stopped after drain timeout")
	}
}

// TestDrainRefusesPendingReady: an authenticated session that sends READY
// after the drain started never gets an entity (no join during drain).
func TestDrainRefusesPendingReady(t *testing.T) {
	m := NewManager(nil)
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	h, err := m.StartZone("noready", Config{Verifier: acceptVerifier{}}, g, tx)
	if err != nil {
		t.Fatal(err)
	}
	c := &wireClient{t: t, f: tx}

	// AUTH only — no READY yet.
	c.auth("dev:Ana")
	waitFor(t, "WELCOME", 2*time.Second, func() bool {
		return l.count("send 2 ") > 0 // MsgWelcome = 2
	})
	l.mu.Lock()
	var session uint64
	for _, e := range l.entries {
		var typ uint8
		var sess uint64
		var sendTick uint64
		if n, _ := fmt.Sscanf(e, "send %d %d %d", &typ, &sess, &sendTick); n == 3 && typ == 2 {
			session = sess
		}
	}
	l.mu.Unlock()
	if session == 0 {
		t.Fatal("no session id")
	}
	c.session = session

	drained := make(chan error, 1)
	go func() { drained <- m.DrainZone("noready", 3*time.Second) }()
	waitFor(t, "drain flag", 2*time.Second, func() bool { return h.Actor.Draining() })

	c.ready() // refused: no entity may be created
	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("DrainZone: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("drain did not finish after refusing the READY")
	}
	g.mu.Lock()
	joins := g.joinCalls
	g.mu.Unlock()
	if joins != 0 {
		t.Fatalf("join calls during drain = %d, want 0", joins)
	}
}

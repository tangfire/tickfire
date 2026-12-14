package main

import (
	"testing"
	"time"

	"github.com/tangfire/tickfire/transport"
	"github.com/tangfire/tickfire/zone"
)

// TestAuthRetransmitResendsWelcome pins the idempotent handshake: a client
// that re-sends AUTH on the same socket before its WELCOME arrives (lossy
// link) gets the WELCOME resent instead of a replay rejection, a second
// session or a duplicate kick.
func TestAuthRetransmitResendsWelcome(t *testing.T) {
	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	metrics := zone.NewMetrics()
	actor := zone.NewActor(zone.Config{
		ZoneID:   "minimal",
		TickRate: 60,
		Verifier: devVerifier{zoneID: "minimal"},
		Metrics:  metrics,
	}, NewMoverGame(), tx)
	stop := make(chan struct{})
	go zone.ReadLoop(tx, actor, stop)
	go actor.Run(stop)
	t.Cleanup(func() { close(stop); _ = tx.Close() })

	b := newBot(t, tx.LocalAddr())
	if err := b.auth("dev:Ana"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.waitWelcome(2 * time.Second); err != nil {
		t.Fatalf("first welcome: %v", err)
	}

	// Duplicate AUTH, same socket and ticket, as a retransmission would be.
	if err := b.auth("dev:Ana"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		welcomes, rejects := len(b.welcomes), len(b.rejects)
		b.mu.Unlock()
		if welcomes >= 2 {
			break
		}
		if rejects > 0 {
			t.Fatal("duplicate AUTH was rejected instead of being idempotent")
		}
		time.Sleep(10 * time.Millisecond)
	}
	b.mu.Lock()
	welcomes, rejects := len(b.welcomes), len(b.rejects)
	b.mu.Unlock()
	if welcomes < 2 {
		t.Fatalf("welcomes = %d, want the WELCOME resent (>=2)", welcomes)
	}
	if rejects > 0 {
		t.Fatalf("rejects = %d, want 0", rejects)
	}
	// The duplicate must not have created or evicted a session.
	rep := metrics.Snapshot(16 * time.Millisecond)
	if rep.AuthAccepted != 1 {
		t.Fatalf("AuthAccepted = %d, want 1 (duplicate AUTH is not a new join)", rep.AuthAccepted)
	}
	if rep.KickDuplicate != 0 {
		t.Fatalf("KickDuplicate = %d, want 0", rep.KickDuplicate)
	}
	t.Logf("idempotent AUTH: welcomes=%d auth_ok=%d kicks=%d", welcomes,
		rep.AuthAccepted, rep.KickDuplicate)
}

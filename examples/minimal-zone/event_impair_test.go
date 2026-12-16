package main

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/testkit/netsim"
	"github.com/tangfire/tickfire/transport"
	"github.com/tangfire/tickfire/zone"
)

// TestEventAckDeliveryUnderImpairment runs the reliable-event lane over a
// deterministic lossy, jittery (hence reordering) link with per-event ACKs:
// one auto-acking observer watches a burst of spawn/despawn events while
// transient bots join and leave. Every seq the session generated must be
// delivered exactly once (a contiguous run with no gaps), nothing may fall
// off the retransmission rotation (EventsDropped = 0), and the link must
// actually have dropped/duplicated packets. This is the Go↔Go half of the
// audit's reorder requirement; the unit tests in zone/event_ack_test.go
// pin the ack semantics themselves.
func TestEventAckDeliveryUnderImpairment(t *testing.T) {
	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := netsim.Config{
		RTT: 60 * time.Millisecond, Jitter: 30 * time.Millisecond,
		Loss: 0.10, Dup: 0.05, Seed: 7,
	}
	wire := netsim.Wrap(tx, cfg)
	metrics := zone.NewMetrics()
	actor := zone.NewActor(zone.Config{
		ZoneID:   "evimp",
		TickRate: 60,
		Verifier: devVerifier{zoneID: "evimp"},
		Metrics:  metrics,
	}, NewMoverGame(), wire)
	stop := make(chan struct{})
	go zone.ReadLoop(wire, actor, stop)
	go actor.Run(stop)
	t.Cleanup(func() { close(stop); _ = wire.Close() })

	// Handshake with retries (packets are being lost) — autoAck bots ack
	// every event arrival from the receive loop, duplicates included.
	join := func(name string, autoAck bool) *bot {
		t.Helper()
		b := newBotMode(t, tx.LocalAddr(), autoAck)
		welcomeDeadline := time.Now().Add(8 * time.Second)
		gotWelcome := false
		for time.Now().Before(welcomeDeadline) && !gotWelcome {
			if err := b.auth("dev:" + name); err != nil {
				t.Fatal(err)
			}
			if _, err := b.waitWelcome(700 * time.Millisecond); err == nil {
				gotWelcome = true
			} else {
				var rej *rejectErr
				if errors.As(err, &rej) {
					t.Fatalf("%s auth rejected under impairment: %v", name, err)
				}
			}
		}
		if !gotWelcome {
			t.Fatalf("%s: no WELCOME after retries under impairment", name)
		}
		spawnDeadline := time.Now().Add(8 * time.Second)
		gotSpawn := false
		for time.Now().Before(spawnDeadline) && !gotSpawn {
			if err := b.send(mustReady(b)); err != nil {
				t.Fatal(err)
			}
			if _, err := b.waitEvent(protocol.EventSpawn, 700*time.Millisecond); err == nil {
				gotSpawn = true
			}
		}
		if !gotSpawn {
			t.Fatalf("%s: no SPAWN after READY retries under impairment", name)
		}
		return b
	}

	observer := join("Obs", true)

	// Each transient joins (its SPAWN fans to the observer) and leaves (its
	// DESPAWN fans too): the observer's session must accumulate a
	// contiguous seq run of 1 + 2*K events.
	const transients = 8
	wantEvents := uint32(1 + 2*transients)
	for i := 0; i < transients; i++ {
		name := fmt.Sprintf("T%02d", i)
		b := join(name, true)
		// Leave, resending until the observer has BOTH the spawn and the
		// despawn of this transient (a lost LEAVE datagram would otherwise
		// wait for the session timeout before the despawn fans out, and the
		// observer's copy of the spawn is its own packet that may lag).
		leave, err := protocol.EncodeLeave(b.nextHeader(protocol.MsgLeave))
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			if err := b.send(leave); err != nil {
				t.Fatal(err)
			}
			if observerSawSpawnAndDespawn(observer, name) {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		if !observerSawSpawnAndDespawn(observer, name) {
			t.Fatalf("transient %s: observer never saw its spawn+despawn pair", name)
		}
	}

	// Let retransmissions settle, then demand the exact contiguous run:
	// every seq from1..wantEvents delivered, nothing extra.
	time.Sleep(1500 * time.Millisecond)
	observer.mu.Lock()
	maxSeen, hasMax := observer.maxEventSeq()
	seen := make(map[uint32]bool, len(observer.seenSeq))
	for seq := range observer.seenSeq {
		seen[seq] = true
	}
	duplicates := observer.duplicates
	reorders := observer.reorders
	observer.mu.Unlock()

	if !hasMax || maxSeen != wantEvents {
		t.Fatalf("max delivered seq = %d (hasMax=%v), want %d", maxSeen, hasMax, wantEvents)
	}
	for seq := uint32(1); seq <= wantEvents; seq++ {
		if !seen[seq] {
			t.Fatalf("gap: seq %d never delivered (exactly-once apply broken)", seq)
		}
	}
	if len(seen) != int(wantEvents) {
		t.Fatalf("distinct seqs = %d, want exactly %d (no phantom or duplicated applies)",
			len(seen), wantEvents)
	}

	rep := metrics.Snapshot(16 * time.Millisecond)
	if rep.EventsDropped != 0 {
		t.Fatalf("EventsDropped = %d, want 0 (every event acked before MaxSends)", rep.EventsDropped)
	}
	if rep.EventsAcked < uint64(wantEvents) {
		t.Fatalf("EventsAcked = %d, want >= %d", rep.EventsAcked, wantEvents)
	}

	dropped, duped, sendDrop, sendDup, ok := netsim.AsImpaired(wire)
	if !ok {
		t.Fatal("fixture is not netsim-wrapped")
	}
	if dropped+duped+sendDrop+sendDup == 0 {
		t.Fatal("impairment counters are all zero: the link was never impaired")
	}
	t.Logf("%s; observer seqs1..%d contiguous (exactly-once); acked=%d dropped=%d; "+
		"client-side reorders=%d duplicate arrivals=%d; link in_drop=%d in_dup=%d out_drop=%d out_dup=%d",
		cfg.Describe(), wantEvents, rep.EventsAcked, rep.EventsDropped,
		reorders, duplicates, dropped, duped, sendDrop, sendDup)
}

// observerSawSpawnAndDespawn reports whether the observer received both the
// SPAWN (by character name) and the matching DESPAWN of that entity.
func observerSawSpawnAndDespawn(obs *bot, name string) bool {
	obs.mu.Lock()
	defer obs.mu.Unlock()
	var target uint16
	foundSpawn := false
	for _, e := range obs.events {
		if e.Kind == protocol.EventSpawn && e.Name == name {
			foundSpawn = true
			target = e.Target
		}
	}
	if !foundSpawn {
		return false
	}
	for _, e := range obs.events {
		if e.Kind == protocol.EventDespawn && e.Target == target {
			return true
		}
	}
	return false
}

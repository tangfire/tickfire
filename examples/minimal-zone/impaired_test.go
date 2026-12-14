package main

import (
	"errors"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/testkit/netsim"
	"github.com/tangfire/tickfire/transport"
	"github.com/tangfire/tickfire/zone"
)

// TestMinimalZoneImpaired runs a join -> move -> observe -> leave chain over
// a link wrapped in testkit/netsim: 80 ms RTT, ±15 ms jitter, 5 % loss and
// 3 % duplication, fixed seed. The handshake retries with a fresh ticket
// (stateless dev tickets), the input batches carry a lead that covers the
// one-way delay, and the movement assertions must still hold.
func TestMinimalZoneImpaired(t *testing.T) {
	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg := netsim.Config{
		RTT: 80 * time.Millisecond, Jitter: 15 * time.Millisecond,
		Loss: 0.05, Dup: 0.03, Seed: 11,
	}
	wire := netsim.Wrap(tx, cfg)
	metrics := zone.NewMetrics()
	actor := zone.NewActor(zone.Config{
		ZoneID:   "minimal",
		TickRate: 60,
		Verifier: devVerifier{zoneID: "minimal"},
		Metrics:  metrics,
	}, NewMoverGame(), wire)
	stop := make(chan struct{})
	go zone.ReadLoop(wire, actor, stop)
	go actor.Run(stop)
	t.Cleanup(func() { close(stop); _ = wire.Close() })

	// joinClient completes AUTH -> WELCOME -> READY -> SPAWN, retrying the
	// handshake while packets are being lost (fresh ticket per attempt).
	joinClient := func(name string) *bot {
		t.Helper()
		b := newBot(t, tx.LocalAddr())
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

	a := joinClient("Ana")
	b := joinClient("Boris")

	// Move Ana forward for ~1 s. Inputs are numbered with a lead of 10 ticks
	// so they are still fresh when the delayed batch reaches the zone.
	lead := 10
	start, ok := a.latestSnapshot()
	if !ok {
		t.Fatal("no first snapshot")
	}
	zBefore := start.Own.Z
	deadline := time.Now().Add(1 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := a.latestSnapshot()
		if !ok {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		data, err := protocol.EncodeInputBatch(a.nextHeader(protocol.MsgInputBatch), protocol.InputBatch{
			Inputs: []protocol.Input{{Tick: snap.ServerTick + uint32(lead), MoveY: 127}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := a.send(data); err != nil {
			t.Fatal(err)
		}
		waitFor := a.snapshotCount()
		for time.Now().Before(deadline) && a.snapshotCount() <= waitFor {
			time.Sleep(3 * time.Millisecond)
		}
	}
	after, _ := a.latestSnapshot()
	if after.Own.Z >= zBefore-0.3 {
		t.Fatalf("no movement under impairment: z %f -> %f", zBefore, after.Own.Z)
	}
	if after.InputAckTick < start.ServerTick {
		t.Fatalf("input ack stuck under impairment: %d", after.InputAckTick)
	}

	// Boris must observe Ana's dot at the moved position despite loss/jitter.
	sawMoved := false
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap, ok := b.latestSnapshot()
		if ok {
			for _, e := range snap.Entities {
				if e.Z < zBefore-0.3 {
					sawMoved = true
				}
			}
		}
		if sawMoved {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sawMoved {
		t.Fatal("Boris never saw Ana's dot move under impairment")
	}

	// Ana leaves; Boris receives the despawn (reliable events retransmit until
	// acked, so one lost copy must not lose the event).
	leave, err := protocol.EncodeLeave(a.nextHeader(protocol.MsgLeave))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.send(leave); err != nil {
		t.Fatal(err)
	}
	if _, err := b.waitEvent(protocol.EventDespawn, 4*time.Second); err != nil {
		t.Fatalf("Boris did not see the despawn under impairment: %v", err)
	}

	dropped, duped, sendDrop, sendDup, ok := netsim.AsImpaired(wire)
	if !ok {
		t.Fatal("fixture is not netsim-wrapped")
	}
	if dropped+duped+sendDrop+sendDup == 0 {
		t.Fatal("impairment counters are all zero: the link was never impaired")
	}
	rep := metrics.Snapshot(16 * time.Millisecond)
	if rep.AuthAccepted < 2 || rep.SnapshotsSent == 0 {
		t.Fatalf("metrics wrong: auth_ok=%d snapshots=%d", rep.AuthAccepted, rep.SnapshotsSent)
	}
	t.Logf("%s; in_drop=%d in_dup=%d out_drop=%d out_dup=%d; ticks=%d snapshots=%d events=%d",
		cfg.Describe(), dropped, duped, sendDrop, sendDup,
		rep.Ticks, rep.SnapshotsSent, rep.EventsSent)
}

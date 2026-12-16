package main

import (
	"net"
	"sync"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
	"github.com/tangfire/tickfire/zone"
)

// bot is a minimal protocol client used by the example's acceptance test.
type bot struct {
	conn      *net.UDPConn
	sessionID uint64
	seq       uint32
	mu        sync.Mutex
	welcomes  []protocol.Welcome
	rejects   []protocol.Reject
	snapshots []protocol.Snapshot
	events    []protocol.Event
	// autoAck acknowledges every event arrival (first-time AND duplicate)
	// from the receive loop, the way a real client must under per-event ACK
	// semantics: a lost ack is recovered by the server's retransmit plus
	// this re-ack. Set before the recv goroutine starts.
	autoAck bool
	// reorders counts events that arrived behind a newer seq (UDP reorder);
	// duplicates counts retransmitted arrivals.
	reorders   int
	duplicates int
	seenSeq    map[uint32]bool
	closed     chan struct{}
	once       sync.Once

	// asm reassembles sharded snapshot frames exactly like the GDScript
	// client (protocol.SnapshotAssembler), so a >55-record frame arrives
	// as parts and is only handed to snapshots when complete. recvLoop is
	// its single writer.
	asm *protocol.SnapshotAssembler
	// frameBytes/frameParts accumulate datagram sizes per pending tick;
	// frameStats records every completed frame (wire contract evidence).
	frameBytes map[uint32]int
	frameStats []frameStat
}

// frameStat is one completed snapshot frame as the client saw it.
type frameStat struct {
	Tick    uint32 `json:"tick"`
	Parts   int    `json:"parts"`
	Records int    `json:"records"`
	Bytes   int    `json:"bytes"`
}

func newBot(t testing.TB, addr *net.UDPAddr) *bot {
	return newBotMode(t, addr, false)
}

// newBotMode is newBot with an explicit auto-ack mode (set before the
// receive goroutine starts, so the flag is never written concurrently).
func newBotMode(t testing.TB, addr *net.UDPAddr, autoAck bool) *bot {
	t.Helper()
	conn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	b := &bot{conn: conn, closed: make(chan struct{}), autoAck: autoAck,
		seenSeq:    make(map[uint32]bool),
		asm:        protocol.NewSnapshotAssembler(),
		frameBytes: make(map[uint32]int)}
	go b.recvLoop()
	t.Cleanup(func() {
		b.once.Do(func() { close(b.closed); conn.Close() })
	})
	return b
}

func (b *bot) recvLoop() {
	buf := make([]byte, 2048)
	for {
		select {
		case <-b.closed:
			return
		default:
		}
		_ = b.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		n, err := b.conn.Read(buf)
		if err != nil {
			continue
		}
		hdr, err := protocol.DecodeHeader(buf[:n])
		if err != nil {
			continue
		}
		b.mu.Lock()
		switch hdr.Type {
		case protocol.MsgWelcome:
			if _, w, err := protocol.DecodeWelcome(buf[:n]); err == nil {
				b.sessionID = hdr.SessionID
				b.welcomes = append(b.welcomes, w)
			}
		case protocol.MsgReject:
			if _, r, err := protocol.DecodeReject(buf[:n]); err == nil {
				b.rejects = append(b.rejects, r)
			}
		case protocol.MsgSnapshot:
			if _, s, err := protocol.DecodeSnapshot(buf[:n]); err == nil {
				b.frameBytes[s.ServerTick] += n
				b.asm.Expire(s.ServerTick)
				if f, ok := b.asm.Push(s); ok {
					b.completeFrame(f, s.ServerTick)
				}
			}
		case protocol.MsgSnapshotPart:
			if _, p, err := protocol.DecodeSnapshotPart(buf[:n]); err == nil {
				tick := p.Snap.ServerTick
				b.frameBytes[tick] += n
				b.asm.Expire(tick)
				if f, ok := b.asm.PushPart(p); ok {
					b.completeFrame(f, tick)
				}
			}
		case protocol.MsgEvent:
			if _, e, err := protocol.DecodeEvent(buf[:n]); err == nil {
				b.events = append(b.events, e)
				// Delivery statistics: an arrival behind a newer seq is a
				// network reorder; a seq already seen is a retransmit.
				if maxSeen, ok := b.maxEventSeq(); ok && e.Seq < maxSeen {
					b.reorders++
				}
				if b.seenSeq[e.Seq] {
					b.duplicates++
				}
				b.seenSeq[e.Seq] = true
				if b.autoAck {
					// Ack this exact seq (per-event ACK contract), including
					// duplicates so a lost ack can be recovered. The header is
					// built inline: nextHeader takes b.mu, which we hold.
					b.seq++
					ack, err := protocol.EncodeEventAck(protocol.Header{
						Magic: protocol.Magic, Version: protocol.Version,
						Type: protocol.MsgEventAck, SessionID: b.sessionID,
						Sequence: b.seq,
					}, protocol.EventAck{Seq: e.Seq})
					if err == nil {
						_, _ = b.conn.Write(ack)
					}
				}
			}
		}
		b.mu.Unlock()
	}
}

// completeFrame hands an assembled frame to the app and records its wire
// stats (caller holds b.mu).
func (b *bot) completeFrame(f protocol.AssembledFrame, tick uint32) {
	b.snapshots = append(b.snapshots, f.Snapshot)
	b.frameStats = append(b.frameStats, frameStat{
		Tick:    tick,
		Parts:   f.Parts,
		Records: len(f.Snapshot.Entities),
		Bytes:   b.frameBytes[tick],
	})
	delete(b.frameBytes, tick)
}

// maxEventSeq reports the highest seq seen so far (caller holds b.mu).
func (b *bot) maxEventSeq() (uint32, bool) {
	var max uint32
	have := false
	for seq := range b.seenSeq {
		if !have || seq > max {
			max = seq
			have = true
		}
	}
	return max, have
}

func (b *bot) nextHeader(t uint8) protocol.Header {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seq++
	return protocol.Header{
		Magic: protocol.Magic, Version: protocol.Version, Type: t,
		SessionID: b.sessionID, Sequence: b.seq,
	}
}

func (b *bot) send(data []byte) error {
	_, err := b.conn.Write(data)
	return err
}

func (b *bot) auth(ticket string) error {
	data, err := protocol.EncodeAuth(b.nextHeader(protocol.MsgAuth), protocol.Auth{
		Ticket: []byte(ticket), ClientNonce: uint64(b.seq),
	})
	if err != nil {
		return err
	}
	return b.send(data)
}

func (b *bot) waitWelcome(timeout time.Duration) (protocol.Welcome, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		if len(b.welcomes) > 0 {
			w := b.welcomes[0]
			b.mu.Unlock()
			return w, nil
		}
		if len(b.rejects) > 0 {
			r := b.rejects[0]
			b.mu.Unlock()
			return protocol.Welcome{}, &rejectErr{r}
		}
		b.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return protocol.Welcome{}, errTimeout("welcome")
}

type rejectErr struct{ r protocol.Reject }

func (e *rejectErr) Error() string { return "rejected" }

type timeoutErr struct{ what string }

func (e *timeoutErr) Error() string { return "timeout waiting for " + e.what }
func errTimeout(what string) error  { return &timeoutErr{what} }

func (b *bot) waitEvent(kind uint8, timeout time.Duration) (protocol.Event, error) {
	deadline := time.Now().Add(timeout)
	seen := 0
	for time.Now().Before(deadline) {
		b.mu.Lock()
		for ; seen < len(b.events); seen++ {
			if b.events[seen].Kind == kind {
				e := b.events[seen]
				b.mu.Unlock()
				return e, nil
			}
		}
		b.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return protocol.Event{}, errTimeout("event")
}

func (b *bot) latestSnapshot() (protocol.Snapshot, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.snapshots) == 0 {
		return protocol.Snapshot{}, false
	}
	return b.snapshots[len(b.snapshots)-1], true
}

func (b *bot) snapshotCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.snapshots)
}

// TestMinimalZoneTwoClients is the example's acceptance test: two clients
// join over real UDP, move, observe each other and leave — the same protocol
// paths the Eldmark adapter uses, with an unrelated game underneath.
func TestMinimalZoneTwoClients(t *testing.T) {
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
	t.Cleanup(func() { close(stop); tx.Close() })

	a := newBot(t, tx.LocalAddr())
	b := newBot(t, tx.LocalAddr())

	// Join.
	if err := a.auth("dev:Ana"); err != nil {
		t.Fatal(err)
	}
	wa, err := a.waitWelcome(2 * time.Second)
	if err != nil {
		t.Fatalf("Ana welcome: %v", err)
	}
	if err := a.send(mustReady(a)); err != nil {
		t.Fatal(err)
	}
	if _, err := a.waitEvent(protocol.EventSpawn, 2*time.Second); err != nil {
		t.Fatalf("Ana spawn: %v", err)
	}

	if err := b.auth("dev:Boris"); err != nil {
		t.Fatal(err)
	}
	if _, err := b.waitWelcome(2 * time.Second); err != nil {
		t.Fatalf("Boris welcome: %v", err)
	}
	if err := b.send(mustReady(b)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.waitEvent(protocol.EventSpawn, 2*time.Second); err != nil {
		t.Fatalf("Boris spawn: %v", err)
	}

	// A rejected ticket must be refused.
	bad := newBot(t, tx.LocalAddr())
	if err := bad.auth("nope"); err != nil {
		t.Fatal(err)
	}
	if _, err := bad.waitWelcome(2 * time.Second); err == nil {
		t.Fatal("invalid ticket accepted")
	}
	bad.mu.Lock()
	badRejects := len(bad.rejects)
	bad.mu.Unlock()
	if badRejects != 1 {
		t.Fatal("invalid ticket got no explicit REJECT")
	}

	// Move Ana forward for ~0.5 s (one batch per snapshot, just in time).
	start, ok := a.latestSnapshot()
	if !ok {
		t.Fatal("no first snapshot")
	}
	zBefore := start.Own.Z
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		snap, ok := a.latestSnapshot()
		if !ok {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		tick := snap.ServerTick + 1
		data, err := protocol.EncodeInputBatch(a.nextHeader(protocol.MsgInputBatch), protocol.InputBatch{
			Inputs: []protocol.Input{{Tick: tick, MoveY: 127}},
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
		t.Fatalf("no movement: z %f -> %f", zBefore, after.Own.Z)
	}
	if after.InputAckTick < start.ServerTick {
		t.Fatalf("input ack stuck: %d", after.InputAckTick)
	}

	// Boris sees Ana's dot in its entity records at a moved position.
	deadline = time.Now().Add(2 * time.Second)
	sawAna := false
	for time.Now().Before(deadline) {
		snap, ok := b.latestSnapshot()
		if ok {
			for _, e := range snap.Entities {
				if e.Z < -0.3 {
					sawAna = true
				}
			}
		}
		if sawAna {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !sawAna {
		t.Fatal("Boris never saw Ana's dot move")
	}

	// Ana leaves; Boris receives the despawn event.
	leave, err := protocol.EncodeLeave(a.nextHeader(protocol.MsgLeave))
	if err != nil {
		t.Fatal(err)
	}
	if err := a.send(leave); err != nil {
		t.Fatal(err)
	}
	if _, err := b.waitEvent(protocol.EventDespawn, 2*time.Second); err != nil {
		t.Fatalf("Boris did not see the despawn: %v", err)
	}

	rep := metrics.Snapshot(16 * time.Millisecond)
	if rep.AuthAccepted != 2 || rep.AuthRejected != 1 || rep.SnapshotsSent == 0 {
		t.Fatalf("metrics wrong: auth_ok=%d auth_rej=%d snapshots=%d",
			rep.AuthAccepted, rep.AuthRejected, rep.SnapshotsSent)
	}
	t.Logf("minimal-zone ok: ticks=%d snapshots=%d events=%d inputs=%d",
		rep.Ticks, rep.SnapshotsSent, rep.EventsSent, rep.InputsAccepted)
	_ = wa
}

func mustReady(b *bot) []byte {
	data, err := protocol.EncodeReady(b.nextHeader(protocol.MsgReady))
	if err != nil {
		panic(err)
	}
	return data
}

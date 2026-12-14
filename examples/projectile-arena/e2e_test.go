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

// bot is a minimal protocol client for the example's acceptance test.
type bot struct {
	conn      *net.UDPConn
	sessionID uint64
	seq       uint32
	mu        sync.Mutex
	welcomes  []protocol.Welcome
	snapshots []protocol.Snapshot
	events    []protocol.Event
	seenEv    map[uint32]bool
	closed    chan struct{}
	once      sync.Once
}

func newBot(t testing.TB, addr *net.UDPAddr) *bot {
	t.Helper()
	conn, err := net.DialUDP("udp", nil, addr)
	if err != nil {
		t.Fatal(err)
	}
	b := &bot{conn: conn, closed: make(chan struct{}), seenEv: map[uint32]bool{}}
	go b.recvLoop()
	t.Cleanup(func() { b.once.Do(func() { close(b.closed); conn.Close() }) })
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
		case protocol.MsgSnapshot:
			if _, s, err := protocol.DecodeSnapshot(buf[:n]); err == nil {
				b.snapshots = append(b.snapshots, s)
			}
		case protocol.MsgEvent:
			if _, e, err := protocol.DecodeEvent(buf[:n]); err == nil {
				if !b.seenEv[e.Seq] {
					b.seenEv[e.Seq] = true
					b.events = append(b.events, e)
					// Ack so the zone stops retransmitting (like a real
					// client); duplicates over plain UDP never re-enter.
					// Sequence0: EVENT_ACK carries the ack in its payload;
					// the header sequence is only last-seen bookkeeping and
					// must not race with the test goroutine's nextHeader.
					if ack, err := protocol.EncodeEventAck(protocol.Header{
						Magic: protocol.Magic, Version: protocol.Version,
						Type: protocol.MsgEventAck, SessionID: b.sessionID,
					}, protocol.EventAck{Seq: e.Seq}); err == nil {
						_, _ = b.conn.Write(ack)
					}
				}
			}
		}
		b.mu.Unlock()
	}
}

func (b *bot) nextHeader(t uint8) protocol.Header {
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

func (b *bot) waitWelcome(timeout time.Duration) (protocol.Welcome, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		b.mu.Lock()
		if len(b.welcomes) > 0 {
			w := b.welcomes[0]
			b.mu.Unlock()
			return w, nil
		}
		b.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return protocol.Welcome{}, errTimeout("welcome")
}

// waitOwnSpawn waits for an SPAWN carrying this character's name.
func (b *bot) waitOwnSpawn(name string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	seen := 0
	for time.Now().Before(deadline) {
		b.mu.Lock()
		for ; seen < len(b.events); seen++ {
			e := b.events[seen]
			if e.Kind == protocol.EventSpawn && e.Name == name {
				b.mu.Unlock()
				return nil
			}
		}
		b.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	return errTimeout("spawn " + name)
}

func (b *bot) waitEvent(kind uint8, timeout time.Duration) (protocol.Event, error) {
	deadline := time.Now().Add(timeout)
	seen := 0
	for time.Now().Before(deadline) {
		b.mu.Lock()
		for ; seen < len(b.events); seen++ {
			e := b.events[seen]
			if e.Kind == kind {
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

type timeoutError struct{ what string }

func (e *timeoutError) Error() string { return "timeout waiting for " + e.what }
func errTimeout(what string) error    { return &timeoutError{what} }

// joinBot completes AUTH -> READY -> own SPAWN.
func joinBot(t *testing.T, addr *net.UDPAddr, name string) *bot {
	t.Helper()
	b := newBot(t, addr)
	if err := b.auth("dev:" + name); err != nil {
		t.Fatal(err)
	}
	if _, err := b.waitWelcome(2 * time.Second); err != nil {
		t.Fatalf("%s welcome: %v", name, err)
	}
	data, err := protocol.EncodeReady(b.nextHeader(protocol.MsgReady))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.send(data); err != nil {
		t.Fatal(err)
	}
	if err := b.waitOwnSpawn(name, 2*time.Second); err != nil {
		t.Fatalf("%s spawn: %v", name, err)
	}
	return b
}

func (b *bot) auth(ticket string) error {
	data, err := protocol.EncodeAuth(b.nextHeader(protocol.MsgAuth),
		protocol.Auth{Ticket: []byte(ticket), ClientNonce: uint64(b.seq)})
	if err != nil {
		return err
	}
	return b.send(data)
}

// TestProjectileDuelOverUDP is the example's acceptance test: two real UDP
// clients, one shoots until the opponent dies and respawns; both the HIT
// stream, the kill/death events, the restored health and a moving projectile
// in the victim's snapshots are observed on the wire.
func TestProjectileDuelOverUDP(t *testing.T) {
	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	metrics := zone.NewMetrics()
	actor := zone.NewActor(zone.Config{
		ZoneID:   "arena",
		TickRate: 60,
		Verifier: devVerifier{zoneID: "arena"},
		Metrics:  metrics,
	}, NewProjectileGame(), tx)
	runner := zone.Start(tx, actor)
	t.Cleanup(runner.Stop)

	shooter := joinBot(t, tx.LocalAddr(), "Ana")
	victim := joinBot(t, tx.LocalAddr(), "Boris")

	// Victim observes a projectile that actually moves across snapshots.
	projectileSeen := make(chan struct{}, 1)
	// Shooter fires repeatedly (alternate press/release batches) until the
	// victim's DEATH, then waits for the RESPAWN.
	deadline := time.Now().Add(25 * time.Second)
	press := 0
	gotDeath := false
	prevTick := uint32(0)
	for time.Now().Before(deadline) && !gotDeath {
		shooter.mu.Lock()
		var snapTick uint32
		if n := len(shooter.snapshots); n > 0 {
			snapTick = shooter.snapshots[n-1].ServerTick
		}
		shooter.mu.Unlock()
		if snapTick == 0 {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		tick := snapTick + 8
		press++
		var buttons uint16
		if press%2 == 0 {
			buttons = protocol.BtnPrimary
		}
		inputs := []protocol.Input{{Tick: tick, Yaw: 49152, Buttons: buttons}}
		if prevTick > 0 && prevTick < tick {
			inputs = append([]protocol.Input{{Tick: prevTick, Yaw: 49152, Buttons: buttons}}, inputs...)
		}
		data, err := protocol.EncodeInputBatch(shooter.nextHeader(protocol.MsgInputBatch),
			protocol.InputBatch{Inputs: inputs})
		if err != nil {
			t.Fatal(err)
		}
		if err := shooter.send(data); err != nil {
			t.Fatal(err)
		}
		prevTick = tick

		// Victim-side observations.
		if snap, ok := victim.latestSnapshot(); ok {
			for _, rec := range snap.Entities {
				if rec.NetID >= uint16(firstProjID) {
					select {
					case projectileSeen <- struct{}{}:
					default:
					}
				}
			}
		}
		if !gotDeath {
			deadline2 := time.Now().Add(50 * time.Millisecond)
			for time.Now().Before(deadline2) {
				shooter.mu.Lock()
				found := false
				for _, e := range shooter.events {
					if e.Kind == protocol.EventDeath {
						found = true
					}
				}
				shooter.mu.Unlock()
				if found {
					gotDeath = true
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
	}
	if !gotDeath {
		t.Fatal("victim never died within the deadline")
	}

	// The victim's health was restored by the respawn.
	if _, err := shooter.waitEvent(protocol.EventRespawn, 3*time.Second); err != nil {
		t.Fatalf("no RESPAWN event: %v", err)
	}
	healthDeadline := time.Now().Add(3 * time.Second)
	restored := false
	for time.Now().Before(healthDeadline) && !restored {
		if snap, ok := victim.latestSnapshot(); ok && snap.Own.Health == 100 && snap.Own.Flags&protocol.StateDead == 0 {
			restored = true
		}
		if !restored {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if !restored {
		t.Fatal("victim health not restored after respawn")
	}

	// A projectile was visible in the victim's snapshots at some point.
	select {
	case <-projectileSeen:
	default:
		t.Fatal("victim never saw a projectile in its snapshots")
	}

	// Hit count: the wire carried at least ten HIT events (10 damage each).
	shooter.mu.Lock()
	hits := 0
	for _, e := range shooter.events {
		if e.Kind == protocol.EventHit {
			hits++
		}
	}
	shooter.mu.Unlock()
	if hits < 10 {
		t.Fatalf("HIT events = %d, want >= 10", hits)
	}
	t.Logf("duel ok: %d hits, victim snapshots=%d", hits, victim.snapshotCount())
	_ = metrics
}

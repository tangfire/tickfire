package zone

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

// orderLog is a shared, ordered record of every interesting call across the
// fake game and the fake transport; tests assert on entry indices to lock
// the per-tick order of the seven contract steps.
type orderLog struct {
	mu      sync.Mutex
	entries []string
}

func (l *orderLog) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, s)
}

func (l *orderLog) index(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, e := range l.entries {
		if e == s {
			return i
		}
	}
	return -1
}

// indexCond returns the index of the first entry satisfying cond.
func (l *orderLog) indexCond(cond func(string) bool) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, e := range l.entries {
		if cond(e) {
			return i
		}
	}
	return -1
}

// sendEntry matches "send <type> <session> <tick>" entries.
func sendEntry(typ uint8, tick uint32) func(string) bool {
	wantType := fmt.Sprintf("send %d ", typ)
	wantTick := fmt.Sprintf(" %d", tick)
	return func(e string) bool {
		return len(e) > len(wantType)+len(wantTick) &&
			e[:len(wantType)] == wantType &&
			e[len(e)-len(wantTick):] == wantTick
	}
}

func (l *orderLog) count(prefix string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, e := range l.entries {
		if len(e) >= len(prefix) && e[:len(prefix)] == prefix {
			n++
		}
	}
	return n
}

// fakeGame records join/leave/step/drain calls and the inputs it receives.
type fakeGame struct {
	log *orderLog

	mu          sync.Mutex
	joinCalls   int
	leaveCalls  int
	drainCalls  int
	joinTick    uint32
	stepCount   int
	stepsByTick map[uint32]int
	// inputConsumed counts, per input tick, how often Step saw that input
	// (the "consumed exactly once" contract).
	inputConsumed map[uint32]int
	joined        map[EntityID]bool
	nextID        EntityID
	emitNext      bool
	lastTick      uint32
	// lastInputs records the input each entity was last stepped with.
	lastInputs map[EntityID]protocol.Input
	// records, when non-nil, replaces the default single-candidate record
	// list (set before Start; read under mu by the actor goroutine).
	records []protocol.EntityRecord
	// lastJoin is the identity the most recent Join received (M6-2A §1.6:
	// proving verified app-data reaches the game untouched).
	lastJoin Identity
}

func newFakeGame(l *orderLog) *fakeGame {
	return &fakeGame{
		log:           l,
		stepsByTick:   map[uint32]int{},
		inputConsumed: map[uint32]int{},
		joined:        map[EntityID]bool{},
		lastInputs:    map[EntityID]protocol.Input{},
		nextID:        7,
	}
}

func (g *fakeGame) Join(tick uint32, who Identity) (EntityID, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.joinCalls++
	g.joinTick = tick
	g.lastJoin = who
	g.emitNext = true // arm the synthetic event now that a session exists
	id := g.nextID
	g.nextID++
	g.joined[id] = true
	g.log.add(fmt.Sprintf("join %d", tick))
	return id, true
}

func (g *fakeGame) Leave(e EntityID, reason uint8) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.leaveCalls++
	delete(g.joined, e)
	g.log.add("leave")
}

func (g *fakeGame) Step(tick uint32, in map[EntityID]protocol.Input, rw map[EntityID]RewindParams) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stepCount++
	g.lastTick = tick
	g.stepsByTick[tick]++
	g.log.add(fmt.Sprintf("step %d", tick))
	for id, input := range in {
		g.inputConsumed[input.Tick]++
		g.lastInputs[id] = input
		g.log.add(fmt.Sprintf("input %d", input.Tick))
	}
}

func (g *fakeGame) DrainEvents() []protocol.Event {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.drainCalls++
	g.log.add(fmt.Sprintf("drain %d", g.lastTick))
	if g.emitNext {
		g.emitNext = false
		return []protocol.Event{{Kind: protocol.EventSpawn, Target: 1, Tick: g.lastTick}}
	}
	return nil
}

func (g *fakeGame) OwnState(e EntityID, tick uint32) (protocol.OwnState, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return protocol.OwnState{}, g.joined[e]
}

func (g *fakeGame) EntityRecords(e EntityID) []protocol.EntityRecord {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.joined[e] {
		return nil
	}
	if g.records != nil {
		return append([]protocol.EntityRecord(nil), g.records...)
	}
	return []protocol.EntityRecord{{NetID: 99}}
}

// fakeTransport is an in-memory transport: injected datagrams flow to the
// reader, every Send is decoded and logged with the actor's current tick.
type fakeTransport struct {
	log     *orderLog
	nowTick func() uint32

	mu     sync.Mutex
	in     chan transport.Datagram
	closed chan struct{}
	once   sync.Once
	sends  int
	raw    [][]byte
}

func newFakeTransport(l *orderLog) *fakeTransport {
	return &fakeTransport{
		log:    l,
		in:     make(chan transport.Datagram, 256),
		closed: make(chan struct{}),
	}
}

func (f *fakeTransport) ReadDatagram() (transport.Datagram, error) {
	select {
	case d := <-f.in:
		return d, nil
	case <-f.closed:
		return transport.Datagram{}, transport.ErrClosed
	}
}

func (f *fakeTransport) Send(to transport.Addr, data []byte) error {
	hdr, err := protocol.DecodeHeader(data)
	if err != nil {
		return nil // tests only care about well-formed sends
	}
	f.mu.Lock()
	f.sends++
	f.raw = append(f.raw, append([]byte(nil), data...))
	f.mu.Unlock()
	tick := uint32(0)
	if f.nowTick != nil {
		tick = f.nowTick()
	}
	f.log.add(fmt.Sprintf("send %d %d %d", hdr.Type, hdr.SessionID, tick))
	return nil
}

func (f *fakeTransport) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func (f *fakeTransport) Stats() transport.Stats { return transport.Stats{} }

func (f *fakeTransport) sendCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sends
}

// snapshots returns every SNAPSHOT datagram sent so far, decoded.
func (f *fakeTransport) snapshots() []protocol.Snapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []protocol.Snapshot
	for _, data := range f.raw {
		hdr, err := protocol.DecodeHeader(data)
		if err != nil || hdr.Type != protocol.MsgSnapshot {
			continue
		}
		if _, snap, err := protocol.DecodeSnapshot(data); err == nil {
			out = append(out, snap)
		}
	}
	return out
}

// snapshotSizes returns the wire length of every SNAPSHOT datagram.
func (f *fakeTransport) snapshotSizes() []int {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []int
	for _, data := range f.raw {
		hdr, err := protocol.DecodeHeader(data)
		if err != nil || hdr.Type != protocol.MsgSnapshot {
			continue
		}
		out = append(out, len(data))
	}
	return out
}

// acceptVerifier accepts any non-empty ticket (tests exercise the wiring,
// not ticket crypto — that lives in the eldmark auth package).
type acceptVerifier struct{}

func (acceptVerifier) Verify(ticket string, now time.Time) (Identity, uint8, error) {
	return Identity{
		UserID: "u1", CharacterID: "c-" + ticket, CharacterName: ticket, ZoneID: "test",
	}, 0, nil
}

// wireClient builds well-formed datagrams and injects them like a real
// socket would.
type wireClient struct {
	t       *testing.T
	f       *fakeTransport
	session uint64
	seq     uint32
}

func (c *wireClient) header(t uint8) protocol.Header {
	c.seq++
	return protocol.Header{
		Magic: protocol.Magic, Version: protocol.Version, Type: t,
		SessionID: c.session, Sequence: c.seq,
	}
}

func (c *wireClient) inject(data []byte) {
	select {
	case c.f.in <- transport.Datagram{From: transport.UDPAddr{}, Data: data, At: time.Now()}:
	default:
		c.t.Fatal("injection channel full")
	}
}

func (c *wireClient) auth(ticket string) {
	data, err := protocol.EncodeAuth(c.header(protocol.MsgAuth),
		protocol.Auth{Ticket: []byte(ticket), ClientNonce: uint64(c.seq)})
	if err != nil {
		c.t.Fatal(err)
	}
	c.inject(data)
}

func (c *wireClient) ready() {
	data, err := protocol.EncodeReady(c.header(protocol.MsgReady))
	if err != nil {
		c.t.Fatal(err)
	}
	c.inject(data)
}

func (c *wireClient) leave() {
	data, err := protocol.EncodeLeave(c.header(protocol.MsgLeave))
	if err != nil {
		c.t.Fatal(err)
	}
	c.inject(data)
}

func (c *wireClient) eventAck(seq uint32) {
	data, err := protocol.EncodeEventAck(c.header(protocol.MsgEventAck),
		protocol.EventAck{Seq: seq})
	if err != nil {
		c.t.Fatal(err)
	}
	c.inject(data)
}

func (c *wireClient) inputBatch(tick uint32, buttons uint16) {
	data, err := protocol.EncodeInputBatch(c.header(protocol.MsgInputBatch),
		protocol.InputBatch{Inputs: []protocol.Input{{Tick: tick, Buttons: buttons}}})
	if err != nil {
		c.t.Fatal(err)
	}
	c.inject(data)
}

func waitFor(t *testing.T, what string, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

// startWiredZone brings up a Runner with the fakes, runs the handshake up to
// READY and returns everything the tests need.
func startWiredZone(t *testing.T) (*Runner, *fakeTransport, *Actor, *fakeGame, *orderLog, *wireClient) {
	t.Helper()
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	actor := NewActor(Config{ZoneID: "order", Verifier: acceptVerifier{}}, g, tx)
	tx.nowTick = actor.CurrentTick
	r := Start(tx, actor)
	t.Cleanup(r.Stop)
	c := &wireClient{t: t, f: tx}
	completeHandshake(t, tx, l, c, g, 1)
	return r, tx, actor, g, l, c
}

// completeHandshake runs AUTH -> WELCOME -> READY -> JOIN for one client.
func completeHandshake(t *testing.T, tx *fakeTransport, l *orderLog,
	c *wireClient, g *fakeGame, wantJoins int) {
	t.Helper()
	c.auth("dev:Ana")
	waitFor(t, "WELCOME", 2*time.Second, func() bool {
		return l.count(fmt.Sprintf("send %d ", protocol.MsgWelcome)) > 0
	})
	// Learn the session id from the recorded WELCOME header.
	l.mu.Lock()
	var session uint64
	for _, e := range l.entries {
		var typ, sess, sendTick uint64
		if n, _ := fmt.Sscanf(e, "send %d %d %d", &typ, &sess, &sendTick); n == 3 &&
			uint8(typ) == protocol.MsgWelcome {
			session = sess
		}
	}
	l.mu.Unlock()
	if session == 0 {
		t.Fatal("no session id from WELCOME")
	}
	c.session = session
	c.ready()
	waitFor(t, "JOIN", 2*time.Second, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return g.joinCalls == wantJoins
	})
}

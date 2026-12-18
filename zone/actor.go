package zone

import (
	"fmt"
	"log/slog"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

// Timing constants (60 Hz unless noted).
const (
	// TimeoutTicks removes a session that has gone silent (10 s).
	TimeoutTicks = 600
	// LoadingTimeoutTicks kicks a session that authenticated but never sent
	// READY (3600 ticks = 60 s, matching Eldmark's LOADING timeout).
	LoadingTimeoutTicks = 3600
	// EventRetransmitTicks is the gap between reliable-event retransmissions
	// (100 ms at 60 Hz).
	EventRetransmitTicks = 6
	// EventMaxSends bounds the retransmission of one event (3 s).
	EventMaxSends = 30
	// InputBatchesPerSecond caps input batch rate per session.
	InputBatchesPerSecond = 200
	// AuthAttemptsPerMinute caps join attempts per address.
	AuthAttemptsPerMinute = 60
	// ControlDrainMax bounds how many control messages one tick processes.
	ControlDrainMax = 256
	// ControlQueueSize bounds the normal control queue (event acks, pings).
	ControlQueueSize = 1024
	// CriticalControlQueueSize bounds the critical queue (AUTH/READY/LEAVE).
	// It is separate so a full normal queue can never starve a READY, and a
	// dropped critical message always has a defined fallback (see pushControl).
	CriticalControlQueueSize = 256
	// SnapshotIntervalTicks is the snapshot cadence (30 Hz at 60 Hz ticks).
	SnapshotIntervalTicks = 2
)

// Config configures a zone actor.
type Config struct {
	ZoneID      string
	TickRate    int
	MaxSessions int
	Verifier    AdmissionVerifier
	Metrics     *Metrics
	Logger      *slog.Logger
	// Visibility filters snapshot entities per recipient (nil = AllVisible).
	Visibility VisibilityPolicy
	// NeutralInput synthesizes substitute inputs for silent ticks
	// (nil = DefaultNeutralInput).
	NeutralInput NeutralInputPolicy
	// Persistence receives session start/end notifications (nil = none).
	Persistence PersistenceHook
}

// ControlKind classifies messages handed from the reader to the actor.
type ControlKind int

const (
	CtrlAuth ControlKind = iota
	CtrlReady
	CtrlLeave
	CtrlEventAck
	CtrlOther
)

// ControlMessage is one non-input datagram routed to the actor.
type ControlMessage struct {
	Kind     ControlKind
	From     transport.Addr
	Header   protocol.Header
	Payload  []byte
	Received time.Time
}

// Actor is the single writer of one zone's state (blueprint B1). Everything
// that mutates sessions or queues happens inside Run's tick loop; the
// simulation itself lives behind the Game interface.
type Actor struct {
	cfg   Config
	game  Game
	tx    transport.Transport
	sched *Scheduler
	m     *Metrics
	log   *slog.Logger

	// controlCh carries normal control (event acks, pings, unknown types).
	controlCh chan ControlMessage
	// criticalCh carries AUTH/READY/LEAVE so they are drained first and only
	// dropped as a last resort with a defined fallback (contract section 4:
	// critical control must not be silently lost leaving a half session).
	criticalCh chan ControlMessage

	// sessionIndex lets the reader resolve a session id without touching the
	// actor-owned maps.
	sessionIndex sync.Map

	sessions      map[uint64]*Session
	byAddr        map[string]uint64
	byCharacter   map[string]uint64
	nextSessionID uint64
	tick          uint32
	// tickMirror lets the reader read the tick without a data race.
	tickMirror atomic.Uint32

	// authRate tracks join attempts per address within a sliding minute.
	authRate map[string]*rateWindow

	// pendingForce marks sessions that need an immediate snapshot (spawn).
	pendingForce map[uint64]bool

	// done is closed when Run exits, through Stop or a fatal adapter error.
	done chan struct{}

	// draining blocks new joins (graceful drain, contract section 10).
	draining atomic.Bool
}

type rateWindow struct {
	start time.Time
	count int
}

// NewActor wires a zone actor on top of a transport and a game adapter.
func NewActor(cfg Config, game Game, tx transport.Transport) *Actor {
	if cfg.TickRate <= 0 {
		cfg.TickRate = 60
	}
	if cfg.MaxSessions <= 0 {
		cfg.MaxSessions = 32
	}
	if cfg.Metrics == nil {
		cfg.Metrics = NewMetrics()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Visibility == nil {
		cfg.Visibility = AllVisible{}
	}
	interval := time.Second / time.Duration(cfg.TickRate)
	return &Actor{
		cfg: cfg, game: game, tx: tx,
		sched:        NewScheduler(interval),
		m:            cfg.Metrics,
		log:          cfg.Logger,
		controlCh:    make(chan ControlMessage, ControlQueueSize),
		criticalCh:   make(chan ControlMessage, CriticalControlQueueSize),
		sessions:     make(map[uint64]*Session),
		byAddr:       make(map[string]uint64),
		byCharacter:  make(map[string]uint64),
		authRate:     make(map[string]*rateWindow),
		pendingForce: make(map[uint64]bool),
		done:         make(chan struct{}),
	}
}

// ControlChannel is where the reader pushes non-input messages. It is bounded:
// when full the message is dropped and counted (never blocks the reader).
func (a *Actor) ControlChannel() chan<- ControlMessage { return a.controlCh }

// CurrentTick is the actor's tick, readable by the reader for PONG replies.
func (a *Actor) CurrentTick() uint32 { return a.tickMirror.Load() }

// Metrics exposes the zone metrics.
func (a *Actor) Metrics() *Metrics { return a.m }

// LookupSession lets the reader resolve a session id to its mailbox.
func (a *Actor) LookupSession(id uint64) *Session {
	if s, ok := a.sessionIndex.Load(id); ok {
		return s.(*Session)
	}
	return nil
}

// Run drives the fixed-tick loop until stop is closed or the adapter fails
// fatally. Run is single-shot: it closes Done on the way out, which the
// Runner uses to tear the transport and reader down as well.
func (a *Actor) Run(stop <-chan struct{}) {
	defer close(a.done)
	for {
		lag, reset := a.sched.Wait()
		select {
		case <-stop:
			return
		default:
		}
		a.tick++
		a.tickMirror.Store(a.tick)
		start := time.Now()
		if err := a.safeStep(); err != nil {
			// Contract section 5: a fatal zone error is logged with its
			// stack, counted, and stops THIS zone's loop — it never panics
			// the process. Cleanup (transport/reader) is the Runner's job.
			a.log.Error("fatal zone error: stopping zone tick loop",
				"zone", a.cfg.ZoneID, "tick", a.tick, "err", err)
			return
		}
		a.m.ObserveTick(time.Since(start), lag, reset, a.sched.Interval)
	}
}

// safeStep runs one tick behind a recover boundary. Every Game call (Join,
// Leave, Step, DrainEvents, OwnState, EntityRecords) and the admission
// verifier run inside step, so one recover classifies all adapter failures as fatal:
// the panic is counted in metrics.AdapterPanics and converted to an error
// carrying the stack. Input rejections and game data refusals are NOT panics
// — they stay on their existing metric paths.
func (a *Actor) safeStep() (err error) {
	defer func() {
		if r := recover(); r != nil {
			a.m.IncAdapterPanics()
			err = fmt.Errorf("adapter panic: %v\n%s", r, debug.Stack())
		}
	}()
	a.step()
	return nil
}

// Done is closed when the tick loop exits (Stop or fatal adapter error).
func (a *Actor) Done() <-chan struct{} { return a.done }

// SetDraining switches the zone into graceful drain: new AUTH attempts are
// rejected with RejectFull and new READYs are refused, while sessions
// already in the world keep playing until they leave (or are timed out).
func (a *Actor) SetDraining(v bool) { a.draining.Store(v) }

// Draining reports whether the zone is draining.
func (a *Actor) Draining() bool { return a.draining.Load() }

// step is one full tick in the canonical order: control -> inputs -> simulate
// -> events -> snapshots -> retransmits -> housekeeping.
func (a *Actor) step() {
	tick := a.tick
	a.drainControl(tick)
	inputs, rewind := a.collectInputs(tick)
	a.game.Step(tick, inputs, rewind)
	a.fanoutEvents(tick)
	a.sendSnapshots(tick)
	a.retransmitEvents(tick)
	a.housekeeping(tick)
	a.m.SetSessions(len(a.sessions))
	a.publishSessionTraffic()
}

// publishSessionTraffic hands metrics a stable per-client snapshot (built
// fresh each tick, so readers never observe the actor mutating it).
func (a *Actor) publishSessionTraffic() {
	list := make([]SessionTraffic, 0, len(a.sessions))
	for _, s := range a.sessions {
		list = append(list, SessionTraffic{
			ID:             s.ID,
			BytesIn:        s.BytesIn.Load(),
			BytesOut:       s.BytesOut.Load(),
			InputsAccepted: s.inputsAccepted,
		})
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	a.m.SetSessionTraffic(list)
}

// ---- control plane ----

func (a *Actor) drainControl(tick uint32) {
	budget := ControlDrainMax
	// Critical control first: AUTH/READY/LEAVE must not be starved by a
	// backlog of event acks in the normal queue.
	for budget > 0 {
		select {
		case msg := <-a.criticalCh:
			a.handleControl(msg, tick)
			budget--
		default:
			goto normal
		}
	}
normal:
	for budget > 0 {
		select {
		case msg := <-a.controlCh:
			a.handleControl(msg, tick)
			budget--
		default:
			return
		}
	}
}

func (a *Actor) handleControl(msg ControlMessage, tick uint32) {
	if s := a.sessions[msg.Header.SessionID]; s != nil && msg.Header.Sequence > s.lastClientSeq {
		s.lastClientSeq = msg.Header.Sequence
		s.LastHeard.Store(tick)
	}
	switch msg.Kind {
	case CtrlAuth:
		a.handleAuth(msg, tick)
	case CtrlReady:
		a.handleReady(msg.Header.SessionID, tick)
	case CtrlLeave:
		a.handleLeave(msg.Header.SessionID, tick)
	case CtrlEventAck:
		a.handleEventAck(msg)
	}
}

func (a *Actor) handleAuth(msg ControlMessage, tick uint32) {
	_, authMsg, err := protocol.DecodeAuth(msg.Payload)
	if err != nil {
		a.m.IncAuthRejected()
		return
	}
	// Graceful drain: refuse new joins explicitly (never silently).
	if a.draining.Load() {
		a.m.IncAuthRejected()
		a.sendReject(msg.From, protocol.RejectFull, "zone draining")
		return
	}
	addr := msg.From.String()
	// Idempotent handshake: the same socket re-sent AUTH before its WELCOME
	// arrived (a lossy link). Resend the pending WELCOME instead of consuming
	// the ticket's single-use nonce, which would reject the retry as a replay.
	if oldID, ok := a.byAddr[addr]; ok {
		if old := a.sessions[oldID]; old != nil && old.State == StateAuthenticated {
			a.resendWelcome(old, tick)
			return
		}
	}
	if !a.allowAuth(addr) {
		a.m.IncAuthRateLimit()
		a.sendReject(msg.From, protocol.RejectRateLimit, "too many attempts")
		return
	}
	who, rejectCode, err := a.cfg.Verifier.Verify(string(authMsg.Ticket), time.Now())
	if err != nil {
		a.m.IncAuthRejected()
		a.sendReject(msg.From, rejectCode, err.Error())
		return
	}
	// Bounded verified app-data (M6-2A §1.6): optional and game-interpreted,
	// but the framework caps its size before a session exists.
	if len(who.AppData) > MaxIdentityAppData {
		a.m.IncAuthRejected()
		a.sendReject(msg.From, protocol.RejectBadTicket, "identity app data too large")
		return
	}
	// Single session per character: a new join evicts the old one.
	if oldID, ok := a.byCharacter[who.CharacterID]; ok {
		if old := a.sessions[oldID]; old != nil {
			a.m.IncKickDuplicate()
			a.removeSession(old, tick, protocol.DespawnKick, "duplicate login")
		}
	}
	if len(a.sessions) >= a.cfg.MaxSessions {
		a.m.IncAuthRejected()
		a.sendReject(msg.From, protocol.RejectFull, "zone full")
		return
	}

	a.nextSessionID++
	s := &Session{
		ID: a.nextSessionID, Addr: msg.From,
		Identity: who,
		State:    StateAuthenticated, JoinedTick: tick,
	}
	s.LastHeard.Store(tick)
	a.sessions[s.ID] = s
	a.byAddr[addr] = s.ID
	a.byCharacter[who.CharacterID] = s.ID
	a.sessionIndex.Store(s.ID, s)
	a.m.IncAuthAccepted()

	welcome := protocol.Welcome{
		ServerTick: tick,
		SimVersion: protocol.SimVersion,
		NetID:      0, // assigned on READY
		ZoneID:     a.cfg.ZoneID,
		Name:       who.CharacterName,
	}
	data, err := protocol.EncodeWelcome(a.header(protocol.MsgWelcome, s), welcome)
	if err != nil {
		a.log.Error("encode welcome", "err", err)
		return
	}
	a.sendTo(s, data)
}

// resendWelcome answers a duplicate AUTH from the same socket with a fresh
// WELCOME for the session that AUTH already created.
func (a *Actor) resendWelcome(s *Session, tick uint32) {
	welcome := protocol.Welcome{
		ServerTick: tick,
		SimVersion: protocol.SimVersion,
		NetID:      0,
		ZoneID:     a.cfg.ZoneID,
		Name:       s.Identity.CharacterName,
	}
	data, err := protocol.EncodeWelcome(a.header(protocol.MsgWelcome, s), welcome)
	if err != nil {
		a.log.Error("encode welcome", "err", err)
		return
	}
	a.sendTo(s, data)
}

func (a *Actor) handleReady(id uint64, tick uint32) {
	s := a.sessions[id]
	if s == nil || s.State != StateAuthenticated {
		return
	}
	// Drain started after this session authenticated: do not create its
	// entity (a "new join"); the client times out on the missing spawn and
	// reconnects to another zone or later.
	if a.draining.Load() {
		a.removeSession(s, tick, protocol.DespawnKick, "zone draining")
		return
	}
	entity, ok := a.game.Join(tick, s.Identity)
	if !ok {
		a.removeSession(s, tick, protocol.DespawnKick, "game refused join")
		return
	}
	s.EntityID = entity
	s.Queue = NewInputQueue()
	s.Queue.SetNeutralPolicy(a.cfg.NeutralInput)
	s.Queue.Reset(tick, protocol.Input{Tick: tick})
	s.State = StateInWorld
	s.ReadyTick = tick
	a.pendingForce[s.ID] = true
	// Optional late-join roster: delivered to this session only, through
	// the same sequencing/retransmission path as broadcast events (the
	// game must NOT also queue these bodies via DrainEvents — that would
	// broadcast them to everyone again).
	if je, ok := a.game.(JoinEvents); ok {
		for _, ev := range je.JoinEvents(tick, s.Identity, entity) {
			a.enqueueEvent(s, ev, tick)
		}
	}
	if a.cfg.Persistence != nil {
		a.cfg.Persistence.OnSessionStart(s.Identity, entity, tick)
	}
}

func (a *Actor) handleLeave(id uint64, tick uint32) {
	if s := a.sessions[id]; s != nil {
		a.removeSession(s, tick, protocol.DespawnLeave, "client leave")
	}
}

// handleEventAck processes a per-event acknowledgment: only the named seq
// is removed from the pending set. The old cumulative reading ("everything
// <= seq") let an overtaken ack — seq2 arriving before seq1 on UDP — delete
// the still-unacked seq1, and because retransmits are served from the
// pending set, seq1 was then lost forever. Per-event acks make delivery
// order-independent: a late or duplicate ack is a no-op, never a regression.
func (a *Actor) handleEventAck(msg ControlMessage) {
	_, ack, err := protocol.DecodeEventAck(msg.Payload)
	if err != nil {
		return
	}
	s := a.sessions[msg.Header.SessionID]
	if s == nil || ack.Seq == 0 {
		return // no session; seq0 means "no ack yet" on the wire
	}
	// Exact pending match is the only authority: sequence numbers wrap, so
	// any ordering check against nextEventSeq wrongly rejects an old
	// in-flight seq after the wrap (pending=[MaxUint32,1] with
	// nextEventSeq=1 rejected ACK(MaxUint32) and left the event rotating
	// until it dropped). Unknown, duplicate and already-evicted seqs match
	// nothing — counters stay unchanged, per the per-event ACK contract.
	acked := uint64(0)
	kept := s.pendingEvts[:0]
	for _, p := range s.pendingEvts {
		if p.ev.Seq == ack.Seq {
			acked++
			continue
		}
		kept = append(kept, p)
	}
	s.pendingEvts = kept
	if acked > 0 {
		a.m.IncEventsAcked(acked)
	}
}

// removeSession tears a session down and unregisters it everywhere.
func (a *Actor) removeSession(s *Session, tick uint32, reason uint8, why string) {
	if s.State == StateClosed {
		return
	}
	if s.State == StateInWorld {
		if a.cfg.Persistence != nil {
			a.cfg.Persistence.OnSessionEnd(s.Identity, s.EntityID, reason, tick)
		}
		a.game.Leave(s.EntityID, reason)
	}
	s.State = StateClosed
	delete(a.sessions, s.ID)
	if id, ok := a.byAddr[s.Addr.String()]; ok && id == s.ID {
		delete(a.byAddr, s.Addr.String())
	}
	if id, ok := a.byCharacter[s.Identity.CharacterID]; ok && id == s.ID {
		delete(a.byCharacter, s.Identity.CharacterID)
	}
	a.sessionIndex.Delete(s.ID)
	delete(a.pendingForce, s.ID)
	a.log.Info("session removed", "session", s.ID, "char", s.Identity.CharacterID, "reason", why, "tick", tick)
}

func (a *Actor) allowAuth(addr string) bool {
	now := time.Now()
	w := a.authRate[addr]
	if w == nil || now.Sub(w.start) >= time.Minute {
		a.authRate[addr] = &rateWindow{start: now, count: 1}
		// Opportunistic prune so the map cannot grow unbounded.
		if len(a.authRate) > 4096 {
			for k, v := range a.authRate {
				if now.Sub(v.start) >= time.Minute {
					delete(a.authRate, k)
				}
			}
		}
		return true
	}
	w.count++
	return w.count <= AuthAttemptsPerMinute
}

// ---- inputs ----

// collectInputs pops each session's newest batch (latest wins), pushes its
// records into the per-player input queue with window validation and returns
// this tick's consumed inputs plus rewind parameters for the simulation.
func (a *Actor) collectInputs(tick uint32) (map[EntityID]protocol.Input, map[EntityID]RewindParams) {
	inputs := make(map[EntityID]protocol.Input, len(a.sessions))
	rewind := make(map[EntityID]RewindParams, len(a.sessions))
	for _, s := range a.sessions {
		if s.State != StateInWorld || s.Queue == nil {
			continue
		}
		if batch, viewOffsetQ, clientSeq, ok := s.TakeLatestInput(); ok {
			if clientSeq > s.lastClientSeq {
				s.lastClientSeq = clientSeq
			}
			// Rate limit: count batches per second window.
			now := time.Now()
			if now.Sub(s.rateWindowStart) >= time.Second {
				s.rateWindowStart = now
				s.batchesThisSecond = 0
			}
			s.batchesThisSecond++
			if s.batchesThisSecond > InputBatchesPerSecond {
				s.inputsRejected++
				a.m.IncInputsRejected(uint64(len(batch.Inputs)))
			} else {
				accepted := uint64(0)
				for _, in := range batch.Inputs {
					if s.Queue.Push(in, viewOffsetQ, tick) == PushAccepted {
						accepted++
					} else {
						s.inputsRejected++
					}
				}
				s.inputsAccepted += accepted
				a.m.IncInputsAccepted(accepted)
				if accepted == 0 {
					a.m.IncInputsRejected(uint64(len(batch.Inputs)))
				}
			}
		}
		in := s.Queue.Take(tick)
		inputs[s.EntityID] = in
		vo, lead := s.Queue.RewindParams(tick)
		rewind[s.EntityID] = RewindParams{
			ViewOffsetQ: vo,
			Lead:        lead,
			TypicalLead: s.Queue.TypicalLead(tick),
		}
	}
	return inputs, rewind
}

// ---- events ----

// fanoutEvents assigns a per-session sequence to every game event and queues
// it for reliable delivery (retransmit until acked or bounded out).
func (a *Actor) fanoutEvents(tick uint32) {
	bodies := a.game.DrainEvents()
	if len(bodies) == 0 {
		return
	}
	for _, s := range a.sessions {
		if s.State != StateInWorld {
			continue
		}
		for i := range bodies {
			ev := bodies[i]
			// Do not echo a body's own despawn back to the leaver.
			if ev.Kind == protocol.EventDespawn && ev.Target == uint16(s.EntityID) {
				continue
			}
			a.enqueueEvent(s, ev, tick)
		}
	}
}

// enqueueEvent assigns the session's next sequence, records the event for
// reliable delivery and sends the first copy. Broadcast fanout and the
// optional JoinEvents roster share this path so sequencing, retransmission
// and metrics behave identically for both.
func (a *Actor) enqueueEvent(s *Session, ev protocol.Event, tick uint32) {
	// The recipient's own entity: mark its SPAWN so the client can tell
	// "mine" from "another player's" without guessing from display names
	// (M6-2A §1.6). Generic self marker — the framework knows the session's
	// entity; the game only broadcasts bodies and never sees recipients.
	// Each session gets its own copy, so the flag cannot leak to others.
	if ev.Kind == protocol.EventSpawn && ev.Target == uint16(s.EntityID) {
		ev.Flags |= protocol.SpawnFlagSelf
	}
	s.nextEventSeq++
	if s.nextEventSeq == 0 {
		// seq0 means "no ack yet" on the wire; skip it on wrap so
		// every generated event stays individually ackable.
		s.nextEventSeq++
	}
	ev.Seq = s.nextEventSeq
	s.pendingEvts = append(s.pendingEvts, pendingEvent{ev: ev, sentTick: tick, sends: 1})
	a.sendEvent(s, ev)
}

func (a *Actor) sendEvent(s *Session, ev protocol.Event) {
	data, err := protocol.EncodeEvent(a.header(protocol.MsgEvent, s), ev)
	if err != nil {
		return
	}
	if a.sendTo(s, data) == nil {
		a.m.IncEventsSent()
	}
}

// retransmitEvents resends pending events that were not acked yet.
func (a *Actor) retransmitEvents(tick uint32) {
	for _, s := range a.sessions {
		if len(s.pendingEvts) == 0 {
			continue
		}
		kept := s.pendingEvts[:0]
		for _, p := range s.pendingEvts {
			if tick-p.sentTick < EventRetransmitTicks {
				kept = append(kept, p)
				continue
			}
			if p.sends >= EventMaxSends {
				a.m.AddEventsDropped(1)
				continue
			}
			p.sentTick = tick
			p.sends++
			a.sendEvent(s, p.ev)
			kept = append(kept, p)
		}
		s.pendingEvts = kept
	}
}

// ---- snapshots ----

func (a *Actor) sendSnapshots(tick uint32) {
	for _, s := range a.sessions {
		if s.State != StateInWorld {
			continue
		}
		force := a.pendingForce[s.ID]
		if !force && int(tick)%SnapshotIntervalTicks != int(uint16(s.EntityID))%SnapshotIntervalTicks {
			continue
		}
		delete(a.pendingForce, s.ID)
		a.sendSnapshot(s, tick)
	}
}

// filterVisible applies the zone's VisibilityPolicy to the adapter's
// records. The default AllVisible returns the adapter slice untouched; any
// other policy only narrows it (never invents entities).
func (a *Actor) filterVisible(recipient EntityID, records []protocol.EntityRecord, tick uint32) []protocol.EntityRecord {
	if len(records) == 0 {
		return records
	}
	if _, ok := a.cfg.Visibility.(AllVisible); ok {
		return records
	}
	candidates := make([]EntityID, len(records))
	for i, r := range records {
		candidates[i] = EntityID(r.NetID)
	}
	visible := a.cfg.Visibility.Filter(recipient, candidates, tick)
	if len(visible) == len(records) {
		return records
	}
	keep := make(map[EntityID]bool, len(visible))
	for _, id := range visible {
		keep[id] = true
	}
	out := make([]protocol.EntityRecord, 0, len(visible))
	for _, r := range records {
		if keep[EntityID(r.NetID)] {
			out = append(out, r)
		}
	}
	return out
}

func (a *Actor) sendSnapshot(s *Session, tick uint32) {
	own, ok := a.game.OwnState(s.EntityID, tick)
	if !ok {
		return
	}
	subs := s.Queue.TotalSubstitutions() - s.lastSentSubs
	s.lastSentSubs += subs
	snap := protocol.Snapshot{
		ServerTick:    tick,
		InputAckTick:  s.Queue.AckTick(),
		InputMargin:   s.Queue.PopMinLead(),
		Substitutions: uint16(subs),
		Own:           own,
		Entities:      a.filterVisible(s.EntityID, a.game.EntityRecords(s.EntityID), tick),
	}
	if len(snap.Entities) <= protocol.MaxSnapshotEntities {
		data, err := protocol.EncodeSnapshot(a.header(protocol.MsgSnapshot, s), snap)
		if err != nil {
			// An in-budget frame failed to encode: surface the error and send
			// nothing. Never substitute an empty-entity snapshot — that is the
			// silent-degradation bug this replaces.
			a.m.IncSnapshotEncodeErrors()
			return
		}
		if a.sendTo(s, data) == nil {
			a.m.IncSnapshots()
		}
		return
	}
	// Over the single-datagram budget: shard the frame into MsgSnapshotPart
	// datagrams (wire contract: docs/ARCHITECTURE_V1.md §6/§8). Every part
	// carries the same tick/own-state, so the client keeps progressing while
	// the record set completes; dropping records instead would hide entities
	// with no signal.
	parts := protocol.PartitionEntities(snap.Entities)
	if len(parts) == 0 || len(parts) > protocol.MaxSnapshotParts {
		a.m.IncSnapshotEncodeErrors()
		return
	}
	sent := 0
	for i, chunk := range parts {
		part := protocol.SnapshotPart{
			Snap:      snap,
			PartIndex: uint8(i),
			PartCount: uint8(len(parts)),
		}
		part.Snap.Entities = chunk
		data, err := protocol.EncodeSnapshotPart(a.header(protocol.MsgSnapshotPart, s), part)
		if err != nil {
			a.m.IncSnapshotEncodeErrors()
			break
		}
		if a.sendTo(s, data) != nil {
			break // transport failure already counted by IncSendErrors
		}
		a.m.IncSnapshotParts()
		sent++
	}
	if sent == len(parts) {
		a.m.IncSnapshots()
		a.m.IncSnapshotFramesSharded()
	}
}

// ---- housekeeping ----

func (a *Actor) housekeeping(tick uint32) {
	for _, s := range a.sessions {
		last := s.LastHeard.Load()
		if tick > last && tick-last > TimeoutTicks {
			a.m.IncKickTimeout()
			a.removeSession(s, tick, protocol.DespawnKick, "timeout")
			continue
		}
		if s.State == StateAuthenticated && tick-s.JoinedTick > LoadingTimeoutTicks {
			a.m.IncKickLoading()
			a.removeSession(s, tick, protocol.DespawnKick, "loading timeout")
		}
	}
}

// ---- send helpers ----

func (a *Actor) header(t uint8, s *Session) protocol.Header {
	h := protocol.Header{Magic: protocol.Magic, Version: protocol.Version, Type: t}
	if s != nil {
		h.SessionID = s.ID
		s.outSeq++
		h.Sequence = s.outSeq
		h.Ack = s.lastClientSeq
	}
	return h
}

func (a *Actor) sendTo(s *Session, data []byte) error {
	if err := a.tx.Send(s.Addr, data); err != nil {
		a.m.IncSendErrors()
		return err
	}
	s.BytesOut.Add(uint64(len(data)))
	return nil
}

func (a *Actor) sendReject(to transport.Addr, code uint8, reason string) {
	data, err := protocol.EncodeReject(protocol.Header{
		Magic: protocol.Magic, Version: protocol.Version, Type: protocol.MsgReject,
	}, protocol.Reject{Code: code, Reason: reason})
	if err != nil {
		return
	}
	if err := a.tx.Send(to, data); err != nil {
		a.m.IncSendErrors()
	}
}

// ReadLoop is the transport reader: it decodes only the header, routes input
// batches into per-session mailboxes, answers pings and forwards the rest to
// the actor's control channel. It never blocks on the actor.
func ReadLoop(tx transport.Transport, a *Actor, stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		d, err := tx.ReadDatagram()
		if err != nil {
			if err == transport.ErrClosed {
				return
			}
			continue
		}
		hdr, err := protocol.DecodeHeader(d.Data)
		if err != nil {
			a.m.IncBadDatagrams()
			continue
		}
		if hdr.Type == protocol.MsgAuth {
			a.pushControl(ControlMessage{
				Kind: CtrlAuth, From: d.From, Header: hdr, Payload: d.Data, Received: d.At,
			})
			continue
		}
		s := a.LookupSession(hdr.SessionID)
		if s == nil {
			a.m.IncUnknownSession()
			continue
		}
		s.LastHeard.Store(a.CurrentTick())
		s.BytesIn.Add(uint64(len(d.Data)))
		switch hdr.Type {
		case protocol.MsgInputBatch:
			_, batch, err := protocol.DecodeInputBatch(d.Data)
			if err != nil {
				a.m.IncBadDatagrams()
				continue
			}
			if s.PushLatestInput(batch, batch.ViewOffsetQ, hdr.Sequence) {
				a.m.IncInputOverwrite(1)
			}
		case protocol.MsgPing:
			_, ping, err := protocol.DecodePing(d.Data)
			if err != nil {
				a.m.IncBadDatagrams()
				continue
			}
			pong, err := protocol.EncodePong(protocol.Header{
				Magic: protocol.Magic, Version: protocol.Version, Type: protocol.MsgPong,
				SessionID: s.ID,
			}, protocol.Pong{ClientTime: ping.ClientTime, ServerTick: a.CurrentTick()})
			if err == nil {
				if err := tx.Send(d.From, pong); err != nil {
					a.m.IncSendErrors()
				} else {
					s.BytesOut.Add(uint64(len(pong)))
				}
			}
		default:
			kind := CtrlOther
			switch hdr.Type {
			case protocol.MsgReady:
				kind = CtrlReady
			case protocol.MsgLeave:
				kind = CtrlLeave
			case protocol.MsgEventAck:
				kind = CtrlEventAck
			}
			a.pushControl(ControlMessage{
				Kind: kind, From: d.From, Header: hdr, Payload: d.Data, Received: d.At,
			})
		}
	}
}

// pushControl routes by kind and applies the queue-full policy. Nothing is
// dropped silently: every drop increments a metric and has a defined
// fallback —
//
//   - CtrlAuth: dropped; the client's handshake retransmit (or a fresh
//     ticket on reconnect) retries, as covered by the idempotent-AUTH tests.
//   - CtrlReady: dropped; the session stays StateAuthenticated and is
//     removed by the LoadingTimeoutTicks kick (never a half-created
//     InWorld session) — see TestDroppedReadyFallsBackToLoadingTimeout.
//   - CtrlLeave: dropped; the session is removed by the TimeoutTicks kick.
//   - CtrlEventAck/CtrlOther: dropped; events retransmit up to their bound
//     and the client re-acks, silence is covered by the timeout kick.
func (a *Actor) pushControl(msg ControlMessage) {
	ch := a.controlCh
	if isCriticalControl(msg.Kind) {
		ch = a.criticalCh
	}
	select {
	case ch <- msg:
	default:
		if isCriticalControl(msg.Kind) {
			a.m.IncControlDropsCritical()
		} else {
			a.m.IncControlDrops()
		}
	}
}

// isCriticalControl reports whether a kind must survive a normal-queue
// backlog (contract section 4: critical control is never silently lost).
func isCriticalControl(k ControlKind) bool {
	return k == CtrlAuth || k == CtrlReady || k == CtrlLeave
}

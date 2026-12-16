package zone

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

// Session lifecycle states.
type SessionState int

const (
	// StateAuthenticated: ticket verified, waiting for READY.
	StateAuthenticated SessionState = iota
	// StateInWorld: spawned and simulated.
	StateInWorld
	// StateClosed: removed (leave, kick or timeout).
	StateClosed
)

// pendingEvent is one reliable-class event awaiting acknowledgement.
type pendingEvent struct {
	ev       protocol.Event
	sentTick uint32
	sends    uint32
}

// Session is one connected client inside a zone. The mailbox fields are
// written by the transport reader goroutine and consumed by the zone actor;
// everything else belongs to the actor alone.
type Session struct {
	ID   uint64
	Addr transport.Addr

	// Identity from the verified ticket.
	Identity Identity

	// Mailbox (reader -> actor), guarded by mu.
	mu          sync.Mutex
	latestInput *latestInputBatch

	// LastHeard is the actor's tick of the last packet from this client
	// (written by the reader, read by the actor).
	LastHeard atomic.Uint32

	// Actor-owned state below this line.
	State      SessionState
	EntityID   EntityID
	Queue      *InputQueue
	JoinedTick uint32
	ReadyTick  uint32

	// Sequence bookkeeping.
	outSeq        uint32
	lastClientSeq uint32

	// Event reliability (per-event acks: an EventAck names exactly one seq,
	// so there is no cumulative watermark that a reordered ack could push
	// backwards — see Actor.handleEventAck).
	nextEventSeq uint32
	pendingEvts  []pendingEvent

	// Traffic counters (atomic: BytesIn is written by the reader, BytesOut
	// by the actor; both are read when the actor snapshots per-client stats).
	BytesIn  atomic.Uint64
	BytesOut atomic.Uint64

	// Input accounting.
	batchesThisSecond uint32
	rateWindowStart   time.Time
	inputsAccepted    uint64
	inputsRejected    uint64
	inputDropsMailbox uint64
	lastSentSubs      uint64
}

type latestInputBatch struct {
	batch       protocol.InputBatch
	viewOffsetQ int16
	clientSeq   uint32
}

// PushLatestInput stores only the newest batch for this session: when the
// actor falls behind, older batches are overwritten instead of queueing up
// (blueprint B1: bounded backpressure, latest input wins).
func (s *Session) PushLatestInput(batch protocol.InputBatch, viewOffsetQ int16, clientSeq uint32) (overwrote bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	overwrote = s.latestInput != nil
	if overwrote {
		s.inputDropsMailbox++
	}
	s.latestInput = &latestInputBatch{batch: batch, viewOffsetQ: viewOffsetQ, clientSeq: clientSeq}
	return overwrote
}

// TakeLatestInput pops the newest stored batch, if any.
func (s *Session) TakeLatestInput() (protocol.InputBatch, int16, uint32, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.latestInput == nil {
		return protocol.InputBatch{}, 0, 0, false
	}
	b := s.latestInput
	s.latestInput = nil
	return b.batch, b.viewOffsetQ, b.clientSeq, true
}

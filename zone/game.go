package zone

import (
	"time"

	"github.com/tangfire/tickfire/protocol"
)

// EntityID identifies a simulated body inside a zone. It matches the wire
// width of protocol.EntityRecord.NetID.
type EntityID uint16

// RewindParams carries the lag-compensation inputs the actor derives from a
// player's input queue on the tick the input is consumed.
type RewindParams struct {
	// ViewOffsetQ is the client's view/interp delay in 1/16-tick units.
	ViewOffsetQ int16
	// Lead is how far ahead of the server the consumed input arrived.
	Lead int32
	// TypicalLead is the client's usual lead (median over the recent window).
	TypicalLead int32
}

// MaxIdentityAppData bounds the optional verified app-data a verifier may
// attach to an Identity (M6-2A §1.6): the framework transports it untouched
// and interprets nothing, but caps its size so a runaway verifier cannot
// inflate a session's identity without limit. Over the cap the auth is
// rejected (RejectBadTicket).
const MaxIdentityAppData = 512

// Identity is the verified join identity produced by the admission verifier.
// AppData is an optional, length-bounded, read-only blob the GAME interprets
// (the slice carries its verified realm there); the framework only forwards
// it from the verifier through the session to game.Join.
type Identity struct {
	UserID        string
	CharacterID   string
	CharacterName string
	ZoneID        string
	AppData       []byte
}

// AdmissionVerifier validates a join request (contract section 7). On
// failure it returns a protocol.Reject* code for the client and a
// descriptive error for the log.
type AdmissionVerifier interface {
	Verify(ticket string, now time.Time) (Identity, uint8, error)
}

// TicketVerifier is the historical name for AdmissionVerifier, kept as an
// alias so existing adapters compile unchanged.
//
// Deprecated: use AdmissionVerifier. The alias is removed in v1.0.
type TicketVerifier = AdmissionVerifier

// Game is the simulation adapter a zone actor drives (blueprint B5). The actor
// owns transport, sessions, input queues, sequencing and the tick schedule;
// the implementation owns every game rule. Two independent implementations
// (Eldmark Online and examples/minimal-zone) keep this interface honest.
type Game interface {
	// Join creates the player's entity when the client sends READY; it may
	// refuse (false) for game-side capacity or policy reasons.
	Join(tick uint32, who Identity) (EntityID, bool)
	// Leave removes an entity with a protocol.Despawn* reason.
	Leave(entity EntityID, reason uint8)
	// Step advances the simulation exactly one tick. inputs carries the
	// consumed input of each in-world player (absent players are neutral);
	// rewind carries that tick's lag-compensation parameters.
	Step(tick uint32, inputs map[EntityID]protocol.Input, rewind map[EntityID]RewindParams)
	// DrainEvents returns the events emitted since the last call. Event.Seq
	// is left at 0; the actor assigns a per-session sequence.
	DrainEvents() []protocol.Event
	// OwnState is the authoritative local state of a recipient.
	OwnState(entity EntityID, tick uint32) (protocol.OwnState, bool)
	// EntityRecords lists the other entities the recipient can see.
	EntityRecords(entity EntityID) []protocol.EntityRecord
}

// JoinEvents is an OPTIONAL capability for games that keep a late-join
// roster: the bodies a newcomer must learn about that existing sessions
// already know. Without it, a game that queues roster events through
// DrainEvents broadcasts them to EVERY session, so each join re-sends the
// whole roster to everyone (O(N²) reliable traffic per join wave, each
// copy on the retransmit rotation until individually acked).
//
// When the game implements this interface, the actor calls it right after a
// successful Join for that READY and delivers the returned events ONLY to
// the joining session: each event is assigned that session's next sequence
// and joins its pending set, so retransmission, per-event ACK, drop bounds
// and the EventsSent/EventsAcked metrics work exactly like broadcast
// events — no other session receives them. The game keeps emitting
// newcomer spawns through DrainEvents so existing sessions learn about
// arrivals exactly once.
//
// The framework only handles targeting and delivery; what belongs in the
// roster is entirely the game's rule.
type JoinEvents interface {
	// JoinEvents returns the events for the joining session only, called
	// immediately after Game.Join with the same identity plus the entity
	// Join created. Event.Seq is left at 0; the actor assigns it. The
	// result is never broadcast to other sessions.
	JoinEvents(tick uint32, who Identity, entity EntityID) []protocol.Event
}

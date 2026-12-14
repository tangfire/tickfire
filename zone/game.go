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

// Identity is the verified join identity produced by the admission verifier.
type Identity struct {
	UserID        string
	CharacterID   string
	CharacterName string
	ZoneID        string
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

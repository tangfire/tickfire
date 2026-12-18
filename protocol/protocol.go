// Package protocol defines the Eldmark Online Go Zone wire protocol (DRAFT v1).
//
// All integers are little-endian, matching Godot's PackedByteArray codecs. The
// header layout follows IMPLEMENTATION_BLUEPRINT.md section B4. The protocol is
// application-layer only: transport is plain UDP datagrams, reliability for
// critical events is implemented with bounded retransmission + ack on top.
package protocol

// Magic is the 2-byte datagram marker ("EZ", Eldmark Zone).
const Magic uint16 = 0x5A45

// Version is the protocol version carried in every header. Bump on any
// incompatible layout change; the server rejects other versions.
//
// v2 (replication budget): MSG_SNAPSHOT_PART shards a snapshot frame whose
// entity records exceed one MTU, and EVENT_ACK semantics change from
// cumulative ("all seq <= n") to per-event ("exactly seq n"). Layouts of
// the v1 messages are unchanged, but the semantics and the new message type
// are breaking: a v1 client must not negotiate a v2 zone.
//
// v3 (identity): the EVENT SPAWN payload carries the body's realm and a
// flags byte (bit0 = the recipient's own entity), so clients stop inferring
// identity from display names (M6-2A §1.6). Non-spawn event layouts are
// byte-identical to v2; a v2 client would misparse SPAWN and must not
// negotiate a v3 zone.
const Version uint8 = 3

// MaxDatagram is the largest UDP payload the protocol accepts (blueprint: 1200B).
const MaxDatagram = 1200

// HeaderSize in bytes: magic(2) version(1) type(1) flags(2) session(8) seq(4) ack(4) ackBits(4).
const HeaderSize = 26

// Snapshot wire budget. A snapshot datagram is HeaderSize plus a fixed
// block (tick/ack/margin/subs/flags + own state = 57 B) plus a record-count
// byte plus 20 B per entity record. MsgSnapshotPart inserts its 2 B part
// meta (index/count) between the fixed block and the count byte, so the
// per-record budget is the same for both messages:
//
//	(MsgSnapshot without records)  = HeaderSize + 57 + 1 = 84 B
//	MaxSnapshotEntities           = (MaxDatagram - 84) / 20 = 55
//	(MsgSnapshotPart without recs)= HeaderSize + 57 + 2 + 1 = 86 B -> also 55
//
// A future AEAD/tag must subtract its tag size from MaxDatagram before this
// division (the budget formula is part of the wire contract, see
// docs/ARCHITECTURE_V1.md §6).
const (
	// SnapshotFixedPayload is the shared tick/ack/margin/subs/flags +
	// own-state block (57 B), written by writeSnapshotFixed.
	SnapshotFixedPayload = 57
	// SnapshotFixedBytes is the encoded size of a MsgSnapshot without
	// entity records: header + fixed payload + count byte (84 B).
	SnapshotFixedBytes = HeaderSize + SnapshotFixedPayload + 1
	// EntityRecordBytes is the encoded size of one EntityRecord (20 B).
	EntityRecordBytes = 20
	// MaxSnapshotEntities is the largest record count that fits any snapshot
	// datagram within MaxDatagram (55). Larger sets are sharded into parts.
	MaxSnapshotEntities = (MaxDatagram - SnapshotFixedBytes) / EntityRecordBytes
	// SnapshotPartMetaBytes is the part index/count pair after the fixed block.
	SnapshotPartMetaBytes = 2
	// SnapshotPartTimeoutTicks is how long the assembler keeps an incomplete
	// frame before expiring it (3 snapshot intervals at SnapshotInterval=2).
	SnapshotPartTimeoutTicks uint32 = 6
	// MaxSnapshotParts bounds PartCount (u8 on the wire: 255).
	MaxSnapshotParts = 255
)

// Message types.
const (
	MsgAuth         uint8 = 0x01 // Client -> Zone: signed ticket
	MsgWelcome      uint8 = 0x02 // Zone -> Client: session id, spawn, server tick
	MsgReject       uint8 = 0x03 // Zone -> Client: auth/join rejection
	MsgInputBatch   uint8 = 0x10 // Client -> Zone: tick-indexed inputs
	MsgSnapshot     uint8 = 0x11 // Zone -> Client: authoritative state (fits one datagram)
	MsgEvent        uint8 = 0x12 // Zone -> Client: reliable-class game event
	MsgEventAck     uint8 = 0x13 // Client -> Zone: ack of exactly one event seq
	MsgSnapshotPart uint8 = 0x14 // Zone -> Client: one part of a sharded snapshot frame
	MsgReady        uint8 = 0x20 // Client -> Zone: scene loaded, may spawn
	MsgLeave        uint8 = 0x21 // Client -> Zone: graceful disconnect
	MsgPing         uint8 = 0x30 // Client -> Zone: RTT probe
	MsgPong         uint8 = 0x31 // Zone -> Client: RTT reply
)

// Header flags.
const (
	FlagSubstitutedInput uint16 = 1 << 0 // set by the server on synthesized inputs
)

// Reject codes (MsgReject payload byte 0).
const (
	RejectBadTicket   uint8 = 1
	RejectExpired     uint8 = 2
	RejectReplay      uint8 = 3
	RejectWrongZone   uint8 = 4
	RejectVersion     uint8 = 5
	RejectDuplicate   uint8 = 6 // session already active for this character
	RejectFull        uint8 = 7
	RejectProtocolErr uint8 = 8
	RejectRateLimit   uint8 = 9
	// RejectRealm refuses a ticket whose realm this zone does not admit
	// (additive in v3; the payload is a single byte, no layout change).
	RejectRealm uint8 = 10
)

// Input record size: tick(4) moveX(1) moveY(1) yaw(2) pitch(2) buttons(2).
const InputRecordSize = 12

// Button bits, identical to eldmark-original scripts/shared/player_input.gd.
const (
	BtnJump      uint16 = 1 << 0
	BtnSprint    uint16 = 1 << 1
	BtnDodge     uint16 = 1 << 2
	BtnPrimary   uint16 = 1 << 3
	BtnBlock     uint16 = 1 << 4
	BtnAbility1  uint16 = 1 << 5
	BtnAbility2  uint16 = 1 << 6
	BtnAbility3  uint16 = 1 << 7
	BtnInteract  uint16 = 1 << 8
	BtnSwapWpn   uint16 = 1 << 9
	BtnAimLeft   uint16 = 1 << 10
	BtnConsum1   uint16 = 1 << 11
	BtnConsum2   uint16 = 1 << 12
	BtnSubstitut uint16 = 1 << 15 // server-side marker, never accepted from a client
	// ValidButtons masks what a client may set; the server clears everything else.
	ValidButtons uint16 = 0x7FFF
)

// Snapshot own-state flags.
const (
	StateGrounded uint8 = 1 << 0
	StateSprint   uint8 = 1 << 1
	StateDead     uint8 = 1 << 2
)

// Entity record flags.
const (
	EntFlagDead   uint8 = 1 << 0
	EntFlagPlayer uint8 = 1 << 1
)

// Entity action codes (subset of the original action machine).
const (
	ActionNone  uint8 = 0
	ActionLight uint8 = 1
)

// Event kinds (subset of the original EntityEvent.Kind).
const (
	EventHit     uint8 = 1
	EventDeath   uint8 = 2
	EventKill    uint8 = 3
	EventRespawn uint8 = 4
	EventSpawn   uint8 = 0x20
	EventDespawn uint8 = 0x21
)

// Despawn reasons.
const (
	DespawnLeave uint8 = 0
	DespawnKick  uint8 = 1
)

// SPAWN event flags (Event.Flags); the rest is reserved and sent as0.
const (
	// SpawnFlagSelf marks the recipient's own entity: the client must not
	// infer "mine" from display-name equality (M6-2A §1.6).
	SpawnFlagSelf uint8 = 1 << 0
)

// SimVersion identifies the server simulation ruleset sent in WELCOME; the
// client must report the same build id it implements.
const SimVersion uint32 = 1

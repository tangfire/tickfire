package protocol

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// Wire errors returned by the decode helpers.
var (
	ErrTooShort     = errors.New("protocol: datagram shorter than header")
	ErrBadMagic     = errors.New("protocol: bad magic")
	ErrBadVersion   = errors.New("protocol: unsupported protocol version")
	ErrTooLarge     = errors.New("protocol: datagram exceeds MaxDatagram")
	ErrBadType      = errors.New("protocol: unknown message type")
	ErrTruncated    = errors.New("protocol: payload truncated")
	ErrBadFieldSize = errors.New("protocol: field length invalid")
)

// Header is the fixed 24-byte prefix of every datagram.
type Header struct {
	Magic     uint16
	Version   uint8
	Type      uint8
	Flags     uint16
	SessionID uint64
	Sequence  uint32
	Ack       uint32
	AckBits   uint32
}

// Input is one tick of player intent (wire layout of the original PlayerInput).
type Input struct {
	Tick    uint32
	MoveX   int8
	MoveY   int8
	Yaw     uint16
	Pitch   int16
	Buttons uint16
}

// Auth carries the signed join ticket.
type Auth struct {
	Ticket      []byte
	ClientNonce uint64
}

// Welcome is the server's acceptance of an authenticated session.
type Welcome struct {
	ServerTick             uint32
	SimVersion             uint32
	NetID                  uint32
	SpawnX, SpawnY, SpawnZ float32
	Yaw                    float32
	ZoneID                 string
	Name                   string
}

// Reject refuses an auth/join attempt.
type Reject struct {
	Code   uint8
	Reason string
}

// InputBatch is a redundant batch of tick-indexed inputs plus the snapshot ack.
type InputBatch struct {
	AckSnapshotTick uint32
	// ViewOffsetQ is the client's view/interp delay in 1/16-tick units; the
	// server clamps it into the rewind budget (lag compensation).
	ViewOffsetQ int16
	Inputs      []Input
}

// OwnState is the authoritative local player state inside a snapshot.
type OwnState struct {
	X, Y, Z     float32
	VX, VY, VZ  float32
	Yaw         uint16
	Pitch       int16
	Flags       uint8
	Action      uint8
	ActionTick  uint32
	ComboStep   uint8
	Health      uint16
	MaxHealth   uint16
	Coyote      uint8
	JumpBuffer  uint8
	RespawnTick uint32
}

// EntityRecord is one replicated entity in a snapshot.
type EntityRecord struct {
	NetID   uint16
	X, Y, Z float32
	Yaw     uint16
	Health  uint16
	Flags   uint8
	Action  uint8
}

// Snapshot is the periodic authoritative world state.
type Snapshot struct {
	ServerTick    uint32
	InputAckTick  uint32
	InputMargin   int8
	Substitutions uint16
	Flags         uint8
	Own           OwnState
	Entities      []EntityRecord
}

// SnapshotPart is one datagram of a sharded snapshot frame (MsgSnapshotPart).
// The fixed block (ServerTick..Own) is byte-identical to Snapshot's and is
// built once per frame by the sender, so every part carries the same tick,
// input ack and own state; Entities is this part's slice of the frame's
// records. PartIndex/PartCount identify the frame reassembly: PartCount >= 2,
// PartIndex < PartCount, and the parts of one frame are a deterministic
// partition of the record list (order preserved, no record in two parts).
type SnapshotPart struct {
	Snap      Snapshot
	PartIndex uint8
	PartCount uint8
}

// Event is a server-decided game event (damage, death, spawn...).
type Event struct {
	Seq  uint32
	Tick uint32
	Kind uint8
	// HIT
	Attacker   uint16
	Target     uint16
	Amount     uint16
	DamageType uint8
	HitFlags   uint8
	AttackID   uint32
	// DEATH / KILL / RESPAWN / DESPAWN reuse Target; Kill has Killer.
	Killer uint16
	// SPAWN
	Name      string
	X, Y, Z   float32
	Yaw       float32
	MaxHealth uint16
	// Realm is the game-defined faction of the spawned body (0 = unset);
	// Flags carries SpawnFlag* bits. Only the EventSpawn branch encodes
	// them (v3, M6-2A §1.6) — every other kind's bytes are unchanged.
	Realm uint8
	Flags uint8
	// DESPAWN
	Reason uint8
}

// EventAck acknowledges exactly one reliable-class event by sequence number.
// It is NOT cumulative: the server removes only the named seq from its
// pending set, so an ack that overtakes an earlier seq (UDP reordering) can
// never confirm the earlier one. Clients must ack every event they receive,
// including retransmitted duplicates (a lost ack is recovered by the
// server's retransmit + the client's duplicate re-ack).
type EventAck struct {
	Seq uint32
}

// Ping/Pong RTT probes.
type Ping struct {
	ClientTime uint64
}

type Pong struct {
	ClientTime uint64
	ServerTick uint32
}

// ---- encode helpers ----

type writer struct {
	buf []byte
}

func (w *writer) u8(v uint8)   { w.buf = append(w.buf, v) }
func (w *writer) u16(v uint16) { w.buf = binary.LittleEndian.AppendUint16(w.buf, v) }
func (w *writer) i16(v int16)  { w.buf = binary.LittleEndian.AppendUint16(w.buf, uint16(v)) }
func (w *writer) u32(v uint32) { w.buf = binary.LittleEndian.AppendUint32(w.buf, v) }
func (w *writer) u64(v uint64) { w.buf = binary.LittleEndian.AppendUint64(w.buf, v) }
func (w *writer) f32(v float32) {
	w.buf = binary.LittleEndian.AppendUint32(w.buf, math.Float32bits(v))
}
func (w *writer) str(s string) error {
	if len(s) > math.MaxUint16 {
		return ErrBadFieldSize
	}
	w.u16(uint16(len(s)))
	w.buf = append(w.buf, s...)
	return nil
}

type reader struct {
	buf []byte
	err error
}

func (r *reader) need(n int) bool {
	if r.err != nil {
		return false
	}
	if len(r.buf) < n {
		r.err = ErrTruncated
		return false
	}
	return true
}
func (r *reader) u8() uint8 {
	if !r.need(1) {
		return 0
	}
	v := r.buf[0]
	r.buf = r.buf[1:]
	return v
}
func (r *reader) u16() uint16 {
	if !r.need(2) {
		return 0
	}
	v := binary.LittleEndian.Uint16(r.buf)
	r.buf = r.buf[2:]
	return v
}
func (r *reader) i16() int16 { return int16(r.u16()) }
func (r *reader) u32() uint32 {
	if !r.need(4) {
		return 0
	}
	v := binary.LittleEndian.Uint32(r.buf)
	r.buf = r.buf[4:]
	return v
}
func (r *reader) u64() uint64 {
	if !r.need(8) {
		return 0
	}
	v := binary.LittleEndian.Uint64(r.buf)
	r.buf = r.buf[8:]
	return v
}
func (r *reader) f32() float32 {
	if !r.need(4) {
		return 0
	}
	v := math.Float32frombits(binary.LittleEndian.Uint32(r.buf))
	r.buf = r.buf[4:]
	return v
}
func (r *reader) str() string {
	n := int(r.u16())
	if r.err != nil || n > len(r.buf) {
		r.err = ErrTruncated
		return ""
	}
	s := string(r.buf[:n])
	r.buf = r.buf[n:]
	return s
}
func (r *reader) bytes(n int) []byte {
	if !r.need(n) {
		return nil
	}
	b := make([]byte, n)
	copy(b, r.buf[:n])
	r.buf = r.buf[n:]
	return b
}

func putHeader(w *writer, h Header) {
	w.u16(Magic)
	w.u8(Version)
	w.u8(h.Type)
	w.u16(h.Flags)
	w.u64(h.SessionID)
	w.u32(h.Sequence)
	w.u32(h.Ack)
	w.u32(h.AckBits)
}

// DecodeHeader parses and validates only the fixed header.
func DecodeHeader(b []byte) (Header, error) {
	var h Header
	if len(b) < HeaderSize {
		return h, ErrTooShort
	}
	if len(b) > MaxDatagram {
		return h, ErrTooLarge
	}
	h.Magic = binary.LittleEndian.Uint16(b[0:])
	if h.Magic != Magic {
		return h, ErrBadMagic
	}
	h.Version = b[2]
	if h.Version != Version {
		return h, ErrBadVersion
	}
	h.Type = b[3]
	h.Flags = binary.LittleEndian.Uint16(b[4:])
	h.SessionID = binary.LittleEndian.Uint64(b[6:])
	h.Sequence = binary.LittleEndian.Uint32(b[14:])
	h.Ack = binary.LittleEndian.Uint32(b[18:])
	h.AckBits = binary.LittleEndian.Uint32(b[22:])
	return h, nil
}

func encode(h Header, payload func(*writer) error) ([]byte, error) {
	w := &writer{buf: make([]byte, 0, 64)}
	putHeader(w, h)
	if err := payload(w); err != nil {
		return nil, err
	}
	if len(w.buf) > MaxDatagram {
		return nil, ErrTooLarge
	}
	return w.buf, nil
}

func decodePayload(h Header, b []byte, payload func(*reader)) (Header, []byte, error) {
	hh, err := DecodeHeader(b)
	if err != nil {
		return Header{}, nil, err
	}
	if hh.Type != h.Type {
		return Header{}, nil, ErrBadType
	}
	r := &reader{buf: b[HeaderSize:]}
	payload(r)
	if r.err != nil {
		return Header{}, nil, r.err
	}
	return hh, r.buf, nil
}

// ---- public encode/decode ----

// EncodeAuth builds MsgAuth.
func EncodeAuth(h Header, a Auth) ([]byte, error) {
	h.Type = MsgAuth
	return encode(h, func(w *writer) error {
		if len(a.Ticket) > math.MaxUint16 {
			return ErrBadFieldSize
		}
		w.u16(uint16(len(a.Ticket)))
		w.buf = append(w.buf, a.Ticket...)
		w.u64(a.ClientNonce)
		return nil
	})
}

// DecodeAuth parses MsgAuth.
func DecodeAuth(b []byte) (Header, Auth, error) {
	var a Auth
	h, _, err := decodePayload(Header{Type: MsgAuth}, b, func(r *reader) {})
	if err != nil {
		return Header{}, Auth{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	n := int(r.u16())
	if r.err != nil || n < 0 || n > len(r.buf)-8 {
		return Header{}, Auth{}, ErrTruncated
	}
	a.Ticket = r.bytes(n)
	a.ClientNonce = r.u64()
	if r.err != nil {
		return Header{}, Auth{}, r.err
	}
	return h, a, nil
}

// EncodeWelcome builds MsgWelcome.
func EncodeWelcome(h Header, w0 Welcome) ([]byte, error) {
	h.Type = MsgWelcome
	return encode(h, func(w *writer) error {
		w.u32(w0.ServerTick)
		w.u32(w0.SimVersion)
		w.u32(w0.NetID)
		w.f32(w0.SpawnX)
		w.f32(w0.SpawnY)
		w.f32(w0.SpawnZ)
		w.f32(w0.Yaw)
		if err := w.str(w0.ZoneID); err != nil {
			return err
		}
		return w.str(w0.Name)
	})
}

// DecodeWelcome parses MsgWelcome.
func DecodeWelcome(b []byte) (Header, Welcome, error) {
	var w0 Welcome
	h, _, err := decodePayload(Header{Type: MsgWelcome}, b, func(r *reader) {})
	if err != nil {
		return Header{}, Welcome{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	w0.ServerTick = r.u32()
	w0.SimVersion = r.u32()
	w0.NetID = r.u32()
	w0.SpawnX = r.f32()
	w0.SpawnY = r.f32()
	w0.SpawnZ = r.f32()
	w0.Yaw = r.f32()
	w0.ZoneID = r.str()
	w0.Name = r.str()
	if r.err != nil {
		return Header{}, Welcome{}, r.err
	}
	return h, w0, nil
}

// EncodeReject builds MsgReject.
func EncodeReject(h Header, r0 Reject) ([]byte, error) {
	h.Type = MsgReject
	return encode(h, func(w *writer) error {
		w.u8(r0.Code)
		return w.str(r0.Reason)
	})
}

// DecodeReject parses MsgReject.
func DecodeReject(b []byte) (Header, Reject, error) {
	var out Reject
	h, _, err := decodePayload(Header{Type: MsgReject}, b, func(r *reader) {})
	if err != nil {
		return Header{}, Reject{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	out.Code = r.u8()
	out.Reason = r.str()
	if r.err != nil {
		return Header{}, Reject{}, r.err
	}
	return h, out, nil
}

// EncodeInputBatch builds MsgInputBatch.
func EncodeInputBatch(h Header, in InputBatch) ([]byte, error) {
	h.Type = MsgInputBatch
	if len(in.Inputs) > 16 {
		return nil, ErrBadFieldSize
	}
	return encode(h, func(w *writer) error {
		w.u32(in.AckSnapshotTick)
		w.i16(in.ViewOffsetQ)
		w.u8(uint8(len(in.Inputs)))
		for _, v := range in.Inputs {
			w.u32(v.Tick)
			w.u8(uint8(v.MoveX))
			w.u8(uint8(v.MoveY))
			w.u16(v.Yaw)
			w.i16(v.Pitch)
			w.u16(v.Buttons)
		}
		return nil
	})
}

// DecodeInputBatch parses MsgInputBatch with strict size validation.
func DecodeInputBatch(b []byte) (Header, InputBatch, error) {
	var in InputBatch
	h, _, err := decodePayload(Header{Type: MsgInputBatch}, b, func(r *reader) {})
	if err != nil {
		return Header{}, InputBatch{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	in.AckSnapshotTick = r.u32()
	in.ViewOffsetQ = r.i16()
	count := int(r.u8())
	if r.err != nil || count > 16 {
		return Header{}, InputBatch{}, ErrBadFieldSize
	}
	if len(r.buf) != count*InputRecordSize {
		return Header{}, InputBatch{}, ErrTruncated
	}
	in.Inputs = make([]Input, count)
	for i := 0; i < count; i++ {
		in.Inputs[i] = Input{
			Tick:    r.u32(),
			MoveX:   int8(r.u8()),
			MoveY:   int8(r.u8()),
			Yaw:     r.u16(),
			Pitch:   r.i16(),
			Buttons: r.u16(),
		}
	}
	if r.err != nil {
		return Header{}, InputBatch{}, r.err
	}
	return h, in, nil
}

// writeSnapshotFixed emits the snapshot block shared by MsgSnapshot and
// MsgSnapshotPart: tick/ack/margin/substitutions/flags + the own state.
func writeSnapshotFixed(w *writer, s Snapshot) {
	w.u32(s.ServerTick)
	w.u32(s.InputAckTick)
	w.u8(byte(s.InputMargin))
	w.u16(s.Substitutions)
	w.u8(s.Flags)
	w.f32(s.Own.X)
	w.f32(s.Own.Y)
	w.f32(s.Own.Z)
	w.f32(s.Own.VX)
	w.f32(s.Own.VY)
	w.f32(s.Own.VZ)
	w.u16(s.Own.Yaw)
	w.i16(s.Own.Pitch)
	w.u8(s.Own.Flags)
	w.u8(s.Own.Action)
	w.u32(s.Own.ActionTick)
	w.u8(s.Own.ComboStep)
	w.u16(s.Own.Health)
	w.u16(s.Own.MaxHealth)
	w.u8(s.Own.Coyote)
	w.u8(s.Own.JumpBuffer)
	w.u32(s.Own.RespawnTick)
}

// readSnapshotFixed parses the block written by writeSnapshotFixed.
func readSnapshotFixed(r *reader, s *Snapshot) {
	s.ServerTick = r.u32()
	s.InputAckTick = r.u32()
	s.InputMargin = int8(r.u8())
	s.Substitutions = r.u16()
	s.Flags = r.u8()
	s.Own.X = r.f32()
	s.Own.Y = r.f32()
	s.Own.Z = r.f32()
	s.Own.VX = r.f32()
	s.Own.VY = r.f32()
	s.Own.VZ = r.f32()
	s.Own.Yaw = r.u16()
	s.Own.Pitch = r.i16()
	s.Own.Flags = r.u8()
	s.Own.Action = r.u8()
	s.Own.ActionTick = r.u32()
	s.Own.ComboStep = r.u8()
	s.Own.Health = r.u16()
	s.Own.MaxHealth = r.u16()
	s.Own.Coyote = r.u8()
	s.Own.JumpBuffer = r.u8()
	s.Own.RespawnTick = r.u32()
}

// EncodeSnapshot builds MsgSnapshot. Records beyond the single-datagram
// budget (MaxSnapshotEntities) fail with ErrTooLarge — callers shard with
// PartitionEntities + EncodeSnapshotPart instead of dropping records.
func EncodeSnapshot(h Header, s Snapshot) ([]byte, error) {
	h.Type = MsgSnapshot
	if len(s.Entities) > 64 {
		return nil, ErrBadFieldSize
	}
	return encode(h, func(w *writer) error {
		writeSnapshotFixed(w, s)
		w.u8(byte(len(s.Entities)))
		for _, e := range s.Entities {
			writeEntityRecord(w, e)
		}
		return nil
	})
}

// EncodeSnapshotPart builds MsgSnapshotPart: one MTU-sized slice of a
// sharded snapshot frame (see SnapshotPart for the partition contract).
func EncodeSnapshotPart(h Header, p SnapshotPart) ([]byte, error) {
	h.Type = MsgSnapshotPart
	if len(p.Snap.Entities) > 64 {
		return nil, ErrBadFieldSize
	}
	if p.PartCount < 2 || p.PartIndex >= p.PartCount {
		return nil, ErrBadFieldSize
	}
	return encode(h, func(w *writer) error {
		writeSnapshotFixed(w, p.Snap)
		w.u8(p.PartIndex)
		w.u8(p.PartCount)
		w.u8(byte(len(p.Snap.Entities)))
		for _, e := range p.Snap.Entities {
			writeEntityRecord(w, e)
		}
		return nil
	})
}

func writeEntityRecord(w *writer, e EntityRecord) {
	w.u16(e.NetID)
	w.f32(e.X)
	w.f32(e.Y)
	w.f32(e.Z)
	w.u16(e.Yaw)
	w.u16(e.Health)
	w.u8(e.Flags)
	w.u8(e.Action)
}

// PartitionEntities splits recs into deterministic MTU-sized chunks of at
// most MaxSnapshotEntities records each, preserving order (chunk i holds
// records [i*Max, (i+1)*Max)). It returns nil when the records already fit
// a single MsgSnapshot — the caller then sends the unsharded form. The
// returned slices share recs' backing array; treat them as read-only.
func PartitionEntities(recs []EntityRecord) [][]EntityRecord {
	if len(recs) <= MaxSnapshotEntities {
		return nil
	}
	n := (len(recs) + MaxSnapshotEntities - 1) / MaxSnapshotEntities
	out := make([][]EntityRecord, 0, n)
	for start := 0; start < len(recs); start += MaxSnapshotEntities {
		end := start + MaxSnapshotEntities
		if end > len(recs) {
			end = len(recs)
		}
		out = append(out, recs[start:end])
	}
	return out
}

// DecodeSnapshot parses MsgSnapshot.
func DecodeSnapshot(b []byte) (Header, Snapshot, error) {
	var s Snapshot
	h, _, err := decodePayload(Header{Type: MsgSnapshot}, b, func(r *reader) {})
	if err != nil {
		return Header{}, Snapshot{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	readSnapshotFixed(r, &s)
	count := int(r.u8())
	if r.err != nil || count > 64 || len(r.buf) != count*EntityRecordBytes {
		return Header{}, Snapshot{}, ErrTruncated
	}
	s.Entities = make([]EntityRecord, count)
	for i := 0; i < count; i++ {
		s.Entities[i] = readEntityRecord(r)
	}
	if r.err != nil {
		return Header{}, Snapshot{}, r.err
	}
	return h, s, nil
}

// DecodeSnapshotPart parses MsgSnapshotPart.
func DecodeSnapshotPart(b []byte) (Header, SnapshotPart, error) {
	var p SnapshotPart
	h, _, err := decodePayload(Header{Type: MsgSnapshotPart}, b, func(r *reader) {})
	if err != nil {
		return Header{}, SnapshotPart{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	readSnapshotFixed(r, &p.Snap)
	p.PartIndex = r.u8()
	p.PartCount = r.u8()
	count := int(r.u8())
	if r.err != nil || count > 64 || len(r.buf) != count*EntityRecordBytes {
		return Header{}, SnapshotPart{}, ErrTruncated
	}
	if p.PartCount < 2 || p.PartIndex >= p.PartCount {
		return Header{}, SnapshotPart{}, ErrBadFieldSize
	}
	p.Snap.Entities = make([]EntityRecord, count)
	for i := 0; i < count; i++ {
		p.Snap.Entities[i] = readEntityRecord(r)
	}
	if r.err != nil {
		return Header{}, SnapshotPart{}, r.err
	}
	return h, p, nil
}

func readEntityRecord(r *reader) EntityRecord {
	return EntityRecord{
		NetID:  r.u16(),
		X:      r.f32(),
		Y:      r.f32(),
		Z:      r.f32(),
		Yaw:    r.u16(),
		Health: r.u16(),
		Flags:  r.u8(),
		Action: r.u8(),
	}
}

// EncodeEvent builds MsgEvent.
func EncodeEvent(h Header, e Event) ([]byte, error) {
	h.Type = MsgEvent
	return encode(h, func(w *writer) error {
		w.u32(e.Seq)
		w.u32(e.Tick)
		w.u8(e.Kind)
		switch e.Kind {
		case EventHit:
			w.u16(e.Attacker)
			w.u16(e.Target)
			w.u16(e.Amount)
			w.u8(e.DamageType)
			w.u8(e.HitFlags)
			w.u32(e.AttackID)
		case EventDeath, EventKill:
			w.u16(e.Target)
			w.u16(e.Killer)
		case EventRespawn:
			w.u16(e.Target)
		case EventSpawn:
			w.u16(e.Target)
			if err := w.str(e.Name); err != nil {
				return err
			}
			w.f32(e.X)
			w.f32(e.Y)
			w.f32(e.Z)
			w.f32(e.Yaw)
			w.u16(e.MaxHealth)
			w.u8(e.Realm)
			w.u8(e.Flags)
		case EventDespawn:
			w.u16(e.Target)
			w.u8(e.Reason)
		default:
			return ErrBadType
		}
		return nil
	})
}

// DecodeEvent parses MsgEvent.
func DecodeEvent(b []byte) (Header, Event, error) {
	var e Event
	h, _, err := decodePayload(Header{Type: MsgEvent}, b, func(r *reader) {})
	if err != nil {
		return Header{}, Event{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	e.Seq = r.u32()
	e.Tick = r.u32()
	e.Kind = r.u8()
	switch e.Kind {
	case EventHit:
		e.Attacker = r.u16()
		e.Target = r.u16()
		e.Amount = r.u16()
		e.DamageType = r.u8()
		e.HitFlags = r.u8()
		e.AttackID = r.u32()
	case EventDeath, EventKill:
		e.Target = r.u16()
		e.Killer = r.u16()
	case EventRespawn:
		e.Target = r.u16()
	case EventSpawn:
		e.Target = r.u16()
		e.Name = r.str()
		e.X = r.f32()
		e.Y = r.f32()
		e.Z = r.f32()
		e.Yaw = r.f32()
		e.MaxHealth = r.u16()
		e.Realm = r.u8()
		e.Flags = r.u8()
	case EventDespawn:
		e.Target = r.u16()
		e.Reason = r.u8()
	default:
		return Header{}, Event{}, ErrBadType
	}
	if r.err != nil {
		return Header{}, Event{}, r.err
	}
	return h, e, nil
}

// EncodeEventAck builds MsgEventAck.
func EncodeEventAck(h Header, a EventAck) ([]byte, error) {
	h.Type = MsgEventAck
	return encode(h, func(w *writer) error {
		w.u32(a.Seq)
		return nil
	})
}

// DecodeEventAck parses MsgEventAck.
func DecodeEventAck(b []byte) (Header, EventAck, error) {
	var a EventAck
	h, _, err := decodePayload(Header{Type: MsgEventAck}, b, func(r *reader) {})
	if err != nil {
		return Header{}, EventAck{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	a.Seq = r.u32()
	if r.err != nil {
		return Header{}, EventAck{}, r.err
	}
	return h, a, nil
}

// EncodeReady builds MsgReady (payload empty).
func EncodeReady(h Header) ([]byte, error) {
	h.Type = MsgReady
	return encode(h, func(*writer) error { return nil })
}

// EncodeLeave builds MsgLeave (payload empty).
func EncodeLeave(h Header) ([]byte, error) {
	h.Type = MsgLeave
	return encode(h, func(*writer) error { return nil })
}

// EncodePing builds MsgPing.
func EncodePing(h Header, p Ping) ([]byte, error) {
	h.Type = MsgPing
	return encode(h, func(w *writer) error {
		w.u64(p.ClientTime)
		return nil
	})
}

// DecodePing parses MsgPing.
func DecodePing(b []byte) (Header, Ping, error) {
	var p Ping
	h, _, err := decodePayload(Header{Type: MsgPing}, b, func(r *reader) {})
	if err != nil {
		return Header{}, Ping{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	p.ClientTime = r.u64()
	if r.err != nil {
		return Header{}, Ping{}, r.err
	}
	return h, p, nil
}

// EncodePong builds MsgPong.
func EncodePong(h Header, p Pong) ([]byte, error) {
	h.Type = MsgPong
	return encode(h, func(w *writer) error {
		w.u64(p.ClientTime)
		w.u32(p.ServerTick)
		return nil
	})
}

// DecodePong parses MsgPong.
func DecodePong(b []byte) (Header, Pong, error) {
	var p Pong
	h, _, err := decodePayload(Header{Type: MsgPong}, b, func(r *reader) {})
	if err != nil {
		return Header{}, Pong{}, err
	}
	r := &reader{buf: b[HeaderSize:]}
	p.ClientTime = r.u64()
	p.ServerTick = r.u32()
	if r.err != nil {
		return Header{}, Pong{}, r.err
	}
	return h, p, nil
}

// FormatType renders a message type for logs.
func FormatType(t uint8) string {
	return fmt.Sprintf("0x%02X", t)
}

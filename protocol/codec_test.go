package protocol

import (
	"bytes"
	"math"
	"testing"
)

func sampleHeader(t uint8) Header {
	return Header{
		Magic:     Magic,
		Version:   Version,
		Type:      t,
		Flags:     0x0001,
		SessionID: 0x0102030405060708,
		Sequence:  42,
		Ack:       41,
		AckBits:   0xFFFFFFFE,
	}
}

// TestHeaderGolden pins the 24-byte header layout (cross-language contract).
func TestHeaderGolden(t *testing.T) {
	h := sampleHeader(MsgPing)
	b, err := EncodePing(h, Ping{ClientTime: 0x1122334455667788})
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{
		0x45, 0x5A, // magic "EZ"
		0x02,       // version (v2: snapshot parts + per-event ack)
		0x30,       // MsgPing
		0x01, 0x00, // flags
		0x08, 0x07, 0x06, 0x05, 0x04, 0x03, 0x02, 0x01, // session LE
		0x2A, 0x00, 0x00, 0x00, // seq 42
		0x29, 0x00, 0x00, 0x00, // ack 41
		0xFE, 0xFF, 0xFF, 0xFF, // ackBits
		0x88, 0x77, 0x66, 0x55, 0x44, 0x33, 0x22, 0x11, // client time LE
	}
	if !bytes.Equal(b, want) {
		t.Fatalf("ping wire bytes mismatch:\n got %x\nwant %x", b, want)
	}
	got, p, err := DecodePing(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.SessionID != h.SessionID || p.ClientTime != 0x1122334455667788 {
		t.Fatalf("roundtrip mismatch: %+v %+v", got, p)
	}
}

// TestInputBatchGolden pins the input record layout shared with the Godot client.
func TestInputBatchGolden(t *testing.T) {
	in := InputBatch{
		AckSnapshotTick: 1000,
		Inputs: []Input{
			{Tick: 999, MoveX: 127, MoveY: -127, Yaw: 16384, Pitch: -4096, Buttons: BtnJump | BtnPrimary},
			{Tick: 1000, MoveX: 0, MoveY: 0, Yaw: 0, Pitch: 0, Buttons: 0},
		},
	}
	b, err := EncodeInputBatch(sampleHeader(MsgInputBatch), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != HeaderSize+4+2+1+2*InputRecordSize {
		t.Fatalf("unexpected size %d", len(b))
	}
	// First record starts after ack(4)+viewOffset(2)+count(1).
	off := HeaderSize + 7
	if got := b[off : off+4]; !bytes.Equal(got, []byte{0xE7, 0x03, 0x00, 0x00}) {
		t.Fatalf("tick bytes %x", got)
	}
	if b[off+4] != 127 || int8(b[off+5]) != -127 {
		t.Fatalf("move bytes %d %d", b[off+4], b[off+5])
	}
	_, dec, err := DecodeInputBatch(b)
	if err != nil {
		t.Fatal(err)
	}
	if dec.AckSnapshotTick != 1000 || len(dec.Inputs) != 2 || dec.Inputs[0].Tick != 999 ||
		dec.Inputs[0].MoveX != 127 || dec.Inputs[0].MoveY != -127 ||
		dec.Inputs[0].Buttons != BtnJump|BtnPrimary {
		t.Fatalf("roundtrip mismatch %+v", dec)
	}
}

func TestAuthRoundTrip(t *testing.T) {
	in := Auth{Ticket: []byte("signed.ticket.payload"), ClientNonce: 99}
	b, err := EncodeAuth(sampleHeader(MsgAuth), in)
	if err != nil {
		t.Fatal(err)
	}
	_, dec, err := DecodeAuth(b)
	if err != nil {
		t.Fatal(err)
	}
	if dec.ClientNonce != 99 || !bytes.Equal(dec.Ticket, in.Ticket) {
		t.Fatalf("roundtrip mismatch %+v", dec)
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	s := Snapshot{
		ServerTick:    600,
		InputAckTick:  598,
		InputMargin:   -3,
		Substitutions: 7,
		Flags:         1,
		Own: OwnState{
			X: 1.5, Y: 0, Z: -2.25, VX: 4.5, VY: 0, VZ: -0.5,
			Yaw: 40000, Pitch: -1000, Flags: StateGrounded,
			Action: ActionLight, ActionTick: 590, ComboStep: 2,
			Health: 90, MaxHealth: 100, Coyote: 6, JumpBuffer: 0, RespawnTick: 0,
		},
		Entities: []EntityRecord{
			{NetID: 1, X: 1.5, Y: 0, Z: -2.25, Yaw: 40000, Health: 90, Flags: EntFlagPlayer, Action: ActionLight},
			{NetID: 7, X: 0, Y: 0, Z: -5, Yaw: 0, Health: 1, Flags: 0, Action: 0},
		},
	}
	b, err := EncodeSnapshot(sampleHeader(MsgSnapshot), s)
	if err != nil {
		t.Fatal(err)
	}
	if len(b) > MaxDatagram {
		t.Fatalf("snapshot too big: %d", len(b))
	}
	_, dec, err := DecodeSnapshot(b)
	if err != nil {
		t.Fatal(err)
	}
	if dec.ServerTick != 600 || dec.InputAckTick != 598 || dec.InputMargin != -3 ||
		dec.Own.X != 1.5 || dec.Own.Action != ActionLight || dec.Own.ComboStep != 2 ||
		len(dec.Entities) != 2 || dec.Entities[1].NetID != 7 ||
		dec.Entities[1].Health != 1 {
		t.Fatalf("roundtrip mismatch %+v", dec)
	}
	if math.Abs(float64(dec.Own.VZ-(-0.5))) > 1e-6 {
		t.Fatalf("f32 roundtrip %f", dec.Own.VZ)
	}
}

func TestEventRoundTrip(t *testing.T) {
	events := []Event{
		{Seq: 5, Tick: 100, Kind: EventHit, Attacker: 1, Target: 2, Amount: 90, DamageType: 0, HitFlags: 1, AttackID: 1234},
		{Seq: 6, Tick: 120, Kind: EventDeath, Target: 2, Killer: 1},
		{Seq: 7, Tick: 180, Kind: EventRespawn, Target: 2},
		{Seq: 8, Tick: 10, Kind: EventSpawn, Target: 3, Name: "Ana", X: 1, Y: 2, Z: 3, Yaw: 0.5, MaxHealth: 100},
		{Seq: 9, Tick: 20, Kind: EventDespawn, Target: 3, Reason: DespawnLeave},
	}
	for _, e := range events {
		b, err := EncodeEvent(sampleHeader(MsgEvent), e)
		if err != nil {
			t.Fatal(err)
		}
		_, dec, err := DecodeEvent(b)
		if err != nil {
			t.Fatalf("kind %d: %v", e.Kind, err)
		}
		if dec.Seq != e.Seq || dec.Kind != e.Kind || dec.Target != e.Target {
			t.Fatalf("roundtrip mismatch %+v vs %+v", dec, e)
		}
		if e.Kind == EventSpawn && (dec.Name != "Ana" || dec.MaxHealth != 100) {
			t.Fatalf("spawn roundtrip %+v", dec)
		}
		if e.Kind == EventHit && (dec.Amount != 90 || dec.AttackID != 1234) {
			t.Fatalf("hit roundtrip %+v", dec)
		}
	}
}

// TestDecodeRejectsMalformed covers the security-relevant decode paths.
func TestDecodeRejectsMalformed(t *testing.T) {
	valid, err := EncodeInputBatch(sampleHeader(MsgInputBatch), InputBatch{
		AckSnapshotTick: 1, Inputs: []Input{{Tick: 1}},
	})
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string][]byte{
		"empty":        {},
		"short_header": valid[:HeaderSize-1],
		"bad_magic":    append([]byte{0x00, 0x00}, valid[2:]...),
		"bad_version":  append(append([]byte{}, valid[:2]...), append([]byte{0x99}, valid[3:]...)...),
		"oversize":     make([]byte, MaxDatagram+1),
	}
	for name, b := range cases {
		if _, err := DecodeHeader(b); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}

	// Truncated payload: header claims a batch but body is cut.
	trunc := append([]byte{}, valid...)
	trunc = trunc[:len(trunc)-1]
	if _, _, err := DecodeInputBatch(trunc); err == nil {
		t.Error("truncated input batch: expected error")
	}

	// Count/length mismatch: claim 3 records but only 2 present.
	bad := append([]byte{}, valid...)
	bad[HeaderSize+6] = 3
	if _, _, err := DecodeInputBatch(bad); err == nil {
		t.Error("count mismatch: expected error")
	}

	// Wrong type for the decoder.
	if _, _, err := DecodeSnapshot(valid); err == nil {
		t.Error("wrong type: expected error")
	}

	// Unknown event kind.
	ev, err := EncodeEvent(sampleHeader(MsgEvent), Event{Seq: 1, Kind: EventHit})
	if err != nil {
		t.Fatal(err)
	}
	ev[HeaderSize+8] = 0x7F
	if _, _, err := DecodeEvent(ev); err == nil {
		t.Error("unknown event kind: expected error")
	}
}

// TestValidButtonsMask documents the substituted-bit rule: a client cannot set bit 15.
func TestValidButtonsMask(t *testing.T) {
	if BtnSubstitut&ValidButtons != 0 {
		t.Fatal("substituted bit must be outside ValidButtons")
	}
	if ValidButtons != 0x7FFF {
		t.Fatalf("ValidButtons changed: %#x", ValidButtons)
	}
}

// TestSequenceWraparoundRoundTrip pins every u32 sequence/tick field at the
// 32-bit wraparound boundary (contract section 12, layer 1): encode and
// decode must be exact at MaxUint32, with little-endian layout, so a long
// session crossing the wrap cannot corrupt the wire.
func TestSequenceWraparoundRoundTrip(t *testing.T) {
	max := uint32(math.MaxUint32)

	// Header: sequence/ack/ackBits at the boundary, golden byte layout.
	h := sampleHeader(MsgPing)
	h.Sequence, h.Ack, h.AckBits = max, max, max
	b, err := EncodePing(h, Ping{ClientTime: 1})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b[14:26], []byte{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}) {
		t.Fatalf("seq/ack/ackBits bytes at wrap: %x", b[14:26])
	}
	got, _, err := DecodePing(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Sequence != max || got.Ack != max || got.AckBits != max {
		t.Fatalf("header wrap mismatch: %+v", got)
	}

	// InputBatch: snapshot ack and input ticks.
	ib := InputBatch{
		AckSnapshotTick: max,
		Inputs:          []Input{{Tick: max, MoveX: 1}, {Tick: 0}},
	}
	b, err = EncodeInputBatch(sampleHeader(MsgInputBatch), ib)
	if err != nil {
		t.Fatal(err)
	}
	_, decIB, err := DecodeInputBatch(b)
	if err != nil {
		t.Fatal(err)
	}
	if decIB.AckSnapshotTick != max || decIB.Inputs[0].Tick != max || decIB.Inputs[1].Tick != 0 {
		t.Fatalf("input batch wrap mismatch: %+v", decIB)
	}

	// Snapshot: server/ack ticks plus the own-state tick fields.
	s := Snapshot{
		ServerTick:   max,
		InputAckTick: max,
		Own:          OwnState{ActionTick: max, RespawnTick: max},
	}
	b, err = EncodeSnapshot(sampleHeader(MsgSnapshot), s)
	if err != nil {
		t.Fatal(err)
	}
	_, decS, err := DecodeSnapshot(b)
	if err != nil {
		t.Fatal(err)
	}
	if decS.ServerTick != max || decS.InputAckTick != max ||
		decS.Own.ActionTick != max || decS.Own.RespawnTick != max {
		t.Fatalf("snapshot wrap mismatch: %+v", decS)
	}

	// Event / EventAck: the per-session reliable sequence at the boundary.
	b, err = EncodeEvent(sampleHeader(MsgEvent), Event{Seq: max, Tick: max, Kind: EventHit, Target: 2})
	if err != nil {
		t.Fatal(err)
	}
	_, decE, err := DecodeEvent(b)
	if err != nil {
		t.Fatal(err)
	}
	if decE.Seq != max || decE.Tick != max {
		t.Fatalf("event wrap mismatch: %+v", decE)
	}
	b, err = EncodeEventAck(sampleHeader(MsgEventAck), EventAck{Seq: max})
	if err != nil {
		t.Fatal(err)
	}
	_, decA, err := DecodeEventAck(b)
	if err != nil {
		t.Fatal(err)
	}
	if decA.Seq != max {
		t.Fatalf("event ack wrap mismatch: %+v", decA)
	}

	// Welcome / Pong: server tick fields.
	b, err = EncodeWelcome(sampleHeader(MsgWelcome), Welcome{ServerTick: max, ZoneID: "z", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	_, decW, err := DecodeWelcome(b)
	if err != nil {
		t.Fatal(err)
	}
	if decW.ServerTick != max {
		t.Fatalf("welcome wrap mismatch: %+v", decW)
	}
	b, err = EncodePong(sampleHeader(MsgPong), Pong{ServerTick: max})
	if err != nil {
		t.Fatal(err)
	}
	_, decP, err := DecodePong(b)
	if err != nil {
		t.Fatal(err)
	}
	if decP.ServerTick != max {
		t.Fatalf("pong wrap mismatch: %+v", decP)
	}
}

package protocol

import (
	"bytes"
	"fmt"
	"testing"
)

// sampleBudgetSnapshot builds a snapshot with n deterministic records.
func sampleBudgetSnapshot(n int) Snapshot {
	s := Snapshot{
		ServerTick:   1200,
		InputAckTick: 1198,
		InputMargin:  -2,
		Own: OwnState{
			X: 7, Y: 10.2, Z: -8, VX: 0.5, VY: 0, VZ: -0.25,
			Yaw: 16384, Pitch: 0, Flags: StateGrounded,
			Action: ActionLight, ActionTick: 1190, ComboStep: 1,
			Health: 90, MaxHealth: 100, RespawnTick: 0,
		},
		Entities: make([]EntityRecord, n),
	}
	for i := range s.Entities {
		s.Entities[i] = EntityRecord{
			NetID: uint16(i + 1), X: float32(i) * 0.25, Y: 10.2, Z: float32(-i),
			Yaw: uint16(i * 100), Health: 100, Flags: EntFlagPlayer,
		}
	}
	return s
}

// TestSnapshotEncodeBudgetMatrix pins the single-datagram wire budget for
// the record counts around the MTU boundary (audit:0/31/55/56/63/64/65).
// It records the exact byte sizes and asserts that an over-budget encode
// FAILS instead of ever producing a "successful" snapshot with fewer
// records than the caller asked for.
func TestSnapshotEncodeBudgetMatrix(t *testing.T) {
	for _, n := range []int{0, 31, 55, 56, 63, 64, 65} {
		t.Run(fmt.Sprintf("records=%d", n), func(t *testing.T) {
			s := sampleBudgetSnapshot(n)
			b, err := EncodeSnapshot(sampleHeader(MsgSnapshot), s)
			wantBytes := SnapshotFixedBytes + n*EntityRecordBytes
			switch {
			case n <= MaxSnapshotEntities:
				if err != nil {
					t.Fatalf("EncodeSnapshot(%d) failed: %v", n, err)
				}
				if len(b) != wantBytes {
					t.Fatalf("wire bytes = %d, want %d", len(b), wantBytes)
				}
				if len(b) > MaxDatagram {
					t.Fatalf("wire bytes %d exceed MaxDatagram %d", len(b), MaxDatagram)
				}
				_, dec, derr := DecodeSnapshot(b)
				if derr != nil {
					t.Fatalf("decode: %v", derr)
				}
				if len(dec.Entities) != n {
					t.Fatalf("decoded records = %d, want %d (no silent truncation)", len(dec.Entities), n)
				}
			case n <= 64:
				// Within the u8 count field but over the MTU: must error,
				// never encode a shorter record list.
				if err == nil {
					t.Fatalf("EncodeSnapshot(%d) succeeded with %d bytes; over-budget must fail", n, len(b))
				}
				if err != ErrTooLarge {
					t.Fatalf("err = %v, want ErrTooLarge", err)
				}
			default:
				// Beyond the u8 count field entirely.
				if err != ErrBadFieldSize {
					t.Fatalf("err = %v, want ErrBadFieldSize", err)
				}
			}
			t.Logf("records=%d single-frame: bytes=%d err=%v", n, len(b), err)
		})
	}
}

// TestPartitionEntitiesBoundary checks the shard plan for the same matrix:
// nil (no sharding) at or below the budget, deterministic order-preserving
// chunks above it, every chunk encodable as one MsgSnapshotPart within the
// MTU, and the concatenation equal to the input.
func TestPartitionEntitiesBoundary(t *testing.T) {
	for _, n := range []int{0, 31, 55, 56, 63, 64, 65} {
		t.Run(fmt.Sprintf("records=%d", n), func(t *testing.T) {
			s := sampleBudgetSnapshot(n)
			parts := PartitionEntities(s.Entities)
			if n <= MaxSnapshotEntities {
				if parts != nil {
					t.Fatalf("PartitionEntities(%d) = %d chunks, want nil (single frame)", n, len(parts))
				}
				return
			}
			wantChunks := (n + MaxSnapshotEntities - 1) / MaxSnapshotEntities
			if len(parts) != wantChunks {
				t.Fatalf("chunks = %d, want %d", len(parts), wantChunks)
			}
			var joined []EntityRecord
			for i, chunk := range parts {
				if len(chunk) == 0 || len(chunk) > MaxSnapshotEntities {
					t.Fatalf("chunk %d has %d records, want 1..%d", i, len(chunk), MaxSnapshotEntities)
				}
				part := SnapshotPart{Snap: s, PartIndex: uint8(i), PartCount: uint8(len(parts))}
				part.Snap.Entities = chunk
				b, err := EncodeSnapshotPart(sampleHeader(MsgSnapshotPart), part)
				if err != nil {
					t.Fatalf("encode part %d: %v", i, err)
				}
				if len(b) > MaxDatagram {
					t.Fatalf("part %d wire bytes = %d > MaxDatagram", i, len(b))
				}
				_, dec, derr := DecodeSnapshotPart(b)
				if derr != nil {
					t.Fatalf("decode part %d: %v", i, derr)
				}
				if dec.PartIndex != uint8(i) || dec.PartCount != uint8(len(parts)) {
					t.Fatalf("part meta = %d/%d, want %d/%d", dec.PartIndex, dec.PartCount, i, len(parts))
				}
				joined = append(joined, dec.Snap.Entities...)
			}
			if len(joined) != n {
				t.Fatalf("reassembled records = %d, want %d", len(joined), n)
			}
			for i := range joined {
				if joined[i] != s.Entities[i] {
					t.Fatalf("record %d reordered or altered: %+v vs %+v", i, joined[i], s.Entities[i])
				}
			}
			t.Logf("records=%d sharded: parts=%d bytes=%v", n, len(parts), partSizes(parts, s))
		})
	}
}

func partSizes(parts [][]EntityRecord, s Snapshot) []int {
	out := make([]int, len(parts))
	for i, chunk := range parts {
		part := SnapshotPart{Snap: s, PartIndex: uint8(i), PartCount: uint8(len(parts))}
		part.Snap.Entities = chunk
		b, err := EncodeSnapshotPart(sampleHeader(MsgSnapshotPart), part)
		if err != nil {
			out[i] = -1
			continue
		}
		out[i] = len(b)
	}
	return out
}

// TestSnapshotPartRejectsBadMeta pins the part metadata validation: a
// single-part "shard" belongs to MsgSnapshot, and an out-of-range index is
// a field error, not a silent accept.
func TestSnapshotPartRejectsBadMeta(t *testing.T) {
	s := sampleBudgetSnapshot(60)
	parts := PartitionEntities(s.Entities)
	if len(parts) < 2 {
		t.Fatalf("expected sharding for60 records, got %d", len(parts))
	}
	base := SnapshotPart{Snap: s, PartIndex: 0, PartCount: uint8(len(parts))}
	base.Snap.Entities = parts[0]

	single := base
	single.PartCount = 1
	if _, err := EncodeSnapshotPart(sampleHeader(MsgSnapshotPart), single); err != ErrBadFieldSize {
		t.Fatalf("PartCount=1: err = %v, want ErrBadFieldSize", err)
	}
	outOfRange := base
	outOfRange.PartIndex = outOfRange.PartCount
	if _, err := EncodeSnapshotPart(sampleHeader(MsgSnapshotPart), outOfRange); err != ErrBadFieldSize {
		t.Fatalf("PartIndex=PartCount: err = %v, want ErrBadFieldSize", err)
	}
	// Decode side too: build a valid part, then corrupt the meta bytes.
	b, err := EncodeSnapshotPart(sampleHeader(MsgSnapshotPart), base)
	if err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(b)
	// Part meta sits right after the fixed payload (header + 57 B).
	meta := HeaderSize + SnapshotFixedPayload
	bad[meta] = 0   // partIndex = 0 is fine on its own...
	bad[meta+1] = 0 // ...but partCount = 0 makes the frame invalid
	if _, _, err := DecodeSnapshotPart(bad); err != ErrBadFieldSize {
		t.Fatalf("decoded partCount=0: err = %v, want ErrBadFieldSize", err)
	}
}

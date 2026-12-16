package zone

import (
	"fmt"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
)

// setRecords replaces the fake game's record list (safe for the actor
// goroutine; nil falls back to the default single record).
func (g *fakeGame) setRecords(recs []protocol.EntityRecord) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.records = recs
}

// makeRecords builds n distinct entity records.
func makeRecords(n int) []protocol.EntityRecord {
	out := make([]protocol.EntityRecord, n)
	for i := range out {
		out[i] = protocol.EntityRecord{
			NetID:  uint16(i + 1),
			X:      float32(i) * 0.5,
			Y:      10.2,
			Z:      float32(-i),
			Yaw:    uint16(i * 64),
			Health: 100,
			Flags:  protocol.EntFlagPlayer,
		}
	}
	return out
}

func (f *fakeTransport) rawCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.raw)
}

// rawSince returns a copy of the captured datagrams from index i on.
func (f *fakeTransport) rawSince(i int) [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i > len(f.raw) {
		return nil
	}
	out := make([][]byte, len(f.raw)-i)
	copy(out, f.raw[i:])
	return out
}

// startBudgetZone is startWiredZone with the record list installed before
// the handshake, so EVERY snapshot frame (including the join force) carries
// the same record set — no in-flight frame can straddle a capture point.
func startBudgetZone(t *testing.T, n int) (*fakeTransport, *Actor, *orderLog) {
	t.Helper()
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	g.setRecords(makeRecords(n))
	actor := NewActor(Config{ZoneID: "budget", Verifier: acceptVerifier{}}, g, tx)
	tx.nowTick = actor.CurrentTick
	r := Start(tx, actor)
	t.Cleanup(r.Stop)
	c := &wireClient{t: t, f: tx}
	completeHandshake(t, tx, l, c, g, 1)
	return tx, actor, l
}

// TestSnapshotShardingBudget is the P0 regression guard: for record counts
// around the MTU boundary (0,31,55,56,63,64,65) the actor must deliver the
// full set — as one MsgSnapshot within budget, or as a complete
// MsgSnapshotPart frame — and must NEVER emit a "successful" snapshot with
// zero records while entities exist (the old 56+ degradation), nor an
// over-MTU datagram.
func TestSnapshotShardingBudget(t *testing.T) {
	for _, n := range []int{0, 31, 55, 56, 63, 64, 65} {
		t.Run(fmt.Sprintf("records=%d", n), func(t *testing.T) {
			tx, actor, _ := startBudgetZone(t, n)

			// Wait until at least one full frame after the join is on the
			// wire, then analyze the whole captured history (every frame
			// carries the same records, so no capture point can cut one).
			waitFor(t, "snapshot frame", 2*time.Second, func() bool {
				return tx.rawCount() > 0 && countSnapshotDatagrams(tx.rawSince(0)) > 0
			})
			// One more frame so the analysis covers a steady-state frame too.
			before := countSnapshotDatagrams(tx.rawSince(0))
			waitFor(t, "second snapshot frame", 2*time.Second, func() bool {
				return countSnapshotDatagrams(tx.rawSince(0)) > before
			})

			var (
				single  []protocol.Snapshot
				parts   []protocol.SnapshotPart
				sizes   []int
				empty   int
				maxSize int
			)
			for _, raw := range tx.rawSince(0) {
				hdr, err := protocol.DecodeHeader(raw)
				if err != nil {
					t.Fatalf("undecodable datagram: %v", err)
				}
				if len(raw) > maxSize {
					maxSize = len(raw)
				}
				if len(raw) > protocol.MaxDatagram {
					t.Fatalf("datagram of %d bytes exceeds MaxDatagram", len(raw))
				}
				switch hdr.Type {
				case protocol.MsgSnapshot:
					_, snap, err := protocol.DecodeSnapshot(raw)
					if err != nil {
						t.Fatalf("decode MsgSnapshot: %v", err)
					}
					if len(snap.Entities) == 0 && n > 0 {
						empty++ // the silent-degradation bug
					}
					if len(snap.Entities) != n {
						t.Fatalf("MsgSnapshot carried %d records, want %d", len(snap.Entities), n)
					}
					single = append(single, snap)
					sizes = append(sizes, len(raw))
				case protocol.MsgSnapshotPart:
					_, part, err := protocol.DecodeSnapshotPart(raw)
					if err != nil {
						t.Fatalf("decode MsgSnapshotPart: %v", err)
					}
					if len(part.Snap.Entities) == 0 {
						empty++ // a part must never be the empty fallback either
					}
					parts = append(parts, part)
					sizes = append(sizes, len(raw))
				}
			}
			if empty > 0 {
				t.Fatalf("%d empty-entity snapshot datagrams sent with %d records present", empty, n)
			}
			rep := actor.Metrics().Snapshot(16 * time.Millisecond)
			if rep.SnapshotEncodeErrors != 0 {
				t.Fatalf("SnapshotEncodeErrors = %d, want 0", rep.SnapshotEncodeErrors)
			}

			switch {
			case n <= protocol.MaxSnapshotEntities:
				if len(single) == 0 {
					t.Fatal("no single-frame snapshot observed")
				}
				if len(parts) != 0 {
					t.Fatalf("%d parts for an in-budget frame", len(parts))
				}
				wantBytes := protocol.SnapshotFixedBytes + n*protocol.EntityRecordBytes
				for _, sz := range sizes {
					if sz != wantBytes {
						t.Fatalf("wire bytes = %d, want %d", sz, wantBytes)
					}
				}
			default:
				if len(single) != 0 {
					t.Fatalf("%d unsharded snapshots for %d records (over budget)", len(single), n)
				}
				if len(parts) == 0 {
					t.Fatal("no snapshot parts observed")
				}
				if rep.SnapshotFramesSharded == 0 || rep.SnapshotPartsSent == 0 {
					t.Fatalf("sharding metrics: frames=%d parts=%d, want both > 0",
						rep.SnapshotFramesSharded, rep.SnapshotPartsSent)
				}
				// Group the parts by tick: every frame on the wire must
				// assemble to the full record set exactly once.
				byTick := map[uint32][]protocol.SnapshotPart{}
				var order []uint32
				for _, p := range parts {
					if _, seen := byTick[p.Snap.ServerTick]; !seen {
						order = append(order, p.Snap.ServerTick)
					}
					byTick[p.Snap.ServerTick] = append(byTick[p.Snap.ServerTick], p)
				}
				want := makeRecords(n)
				for _, tick := range order {
					group := byTick[tick]
					asm := protocol.NewSnapshotAssembler()
					var frame protocol.AssembledFrame
					var ok bool
					for _, p := range group {
						frame, ok = asm.PushPart(p)
					}
					if !ok {
						t.Fatalf("tick %d: frame incomplete (%d parts, want %d)",
							tick, len(group), group[0].PartCount)
					}
					if len(frame.Snapshot.Entities) != n {
						t.Fatalf("tick %d: assembled %d records, want %d",
							tick, len(frame.Snapshot.Entities), n)
					}
					for i := range want {
						if frame.Snapshot.Entities[i] != want[i] {
							t.Fatalf("tick %d: record %d mismatch", tick, i)
						}
					}
				}
			}

			for i, sz := range sizes {
				t.Logf("records=%d datagram[%d]: %d B", n, i, sz)
			}
			t.Logf("records=%d: single=%d parts=%d maxDatagram=%dB framesSharded=%d",
				n, len(single), len(parts), maxSize, rep.SnapshotFramesSharded)
		})
	}
}

// countSnapshotDatagrams counts MsgSnapshot + MsgSnapshotPart datagrams.
func countSnapshotDatagrams(raw [][]byte) int {
	n := 0
	for _, b := range raw {
		h, err := protocol.DecodeHeader(b)
		if err != nil {
			continue
		}
		if h.Type == protocol.MsgSnapshot || h.Type == protocol.MsgSnapshotPart {
			n++
		}
	}
	return n
}

// TestSnapshotNoEmptyFallbackOnEncodeError locks the "never silently empty"
// contract at the metric level: with records present, a frame either goes
// out complete (single or sharded) or increments SnapshotEncodeErrors —
// there is no third path that reports success with zero entities.
func TestSnapshotNoEmptyFallbackOnEncodeError(t *testing.T) {
	_, actor, _ := startBudgetZone(t, 64)
	rep0 := actor.Metrics().Snapshot(16 * time.Millisecond)
	waitFor(t, "sharded frame", 2*time.Second, func() bool {
		rep := actor.Metrics().Snapshot(16 * time.Millisecond)
		return rep.SnapshotFramesSharded > rep0.SnapshotFramesSharded
	})
	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.SnapshotEncodeErrors != 0 {
		t.Fatalf("SnapshotEncodeErrors = %d, want 0", rep.SnapshotEncodeErrors)
	}
	if rep.SnapshotsSent == 0 {
		t.Fatal("SnapshotsSent = 0 for a sharded frame")
	}
}

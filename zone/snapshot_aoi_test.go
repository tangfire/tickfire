package zone

import (
	"sync"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
)

// aoiPositions is the test's world map for GridAOI: NetID -> (x, z),
// written by the test and read by the actor goroutine through the
// PositionProvider (mutex-guarded).
type aoiPositions struct {
	mu sync.Mutex
	m  map[uint16][2]float64
}

func (p *aoiPositions) set(id uint16, x, z float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.m[id] = [2]float64{x, z}
}

// provider answers for the recipient entity (id7, parked at the origin)
// and every record NetID.
func (p *aoiPositions) provider(id EntityID) (float64, float64, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if id == 7 {
		return 0, 0, true // the recipient itself
	}
	if pos, ok := p.m[uint16(id)]; ok {
		return pos[0], pos[1], true
	}
	return 0, 0, false
}

const (
	aoiCandidateID = uint16(500)
	aoiStaticBase  = uint16(100) //55 statics: 100..154
	aoiStaticCount = 55
)

// aoiRecords builds55 in-view statics plus the moving candidate (56 total,
// over the single-frame budget so every frame is sharded).
func aoiRecords() []protocol.EntityRecord {
	out := make([]protocol.EntityRecord, 0, aoiStaticCount+1)
	for i := 0; i < aoiStaticCount; i++ {
		out = append(out, protocol.EntityRecord{
			NetID:  aoiStaticBase + uint16(i),
			X:      float32(i%11 - 5),
			Y:      10.2,
			Z:      float32(i/11 - 2),
			Health: 100,
		})
	}
	out = append(out, protocol.EntityRecord{NetID: aoiCandidateID, X: 4, Y: 10.2, Z: 0, Health: 100})
	return out
}

func newAOIPositions() *aoiPositions {
	p := &aoiPositions{m: map[uint16][2]float64{}}
	for i := 0; i < aoiStaticCount; i++ {
		p.m[aoiStaticBase+uint16(i)] = [2]float64{float64(i%11 - 5), float64(i/11 - 2)}
	}
	p.m[aoiCandidateID] = [2]float64{4, 0}
	return p
}

// startAOIZone wires a zone whose Visibility is a GridAOI over the test
// map, with the record list installed before the handshake.
func startShardedAOIZone(t *testing.T, pos *aoiPositions) (*fakeTransport, *Actor, *orderLog) {
	t.Helper()
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	g.setRecords(aoiRecords())
	actor := NewActor(Config{
		ZoneID: "aoi", Verifier: acceptVerifier{}, Metrics: NewMetrics(),
		Visibility: NewGridAOI(4, 10, pos.provider),
	}, g, tx)
	tx.nowTick = actor.CurrentTick
	r := Start(tx, actor)
	t.Cleanup(r.Stop)
	c := &wireClient{t: t, f: tx}
	completeHandshake(t, tx, l, c, g, 1)
	return tx, actor, l
}

// latestFrame finds the newest complete snapshot frame in the captured
// datagrams (a sharded frame assembled through SnapshotAssembler, or a
// single MsgSnapshot) and reports its record NetIDs.
func latestFrame(raw [][]byte) (tick uint32, netIDs []uint16, ok bool) {
	byTick := map[uint32][]protocol.SnapshotPart{}
	var singles []protocol.Snapshot
	var ticks []uint32
	seen := map[uint32]bool{}
	for _, b := range raw {
		h, err := protocol.DecodeHeader(b)
		if err != nil {
			continue
		}
		switch h.Type {
		case protocol.MsgSnapshot:
			_, s, err := protocol.DecodeSnapshot(b)
			if err != nil {
				continue
			}
			singles = append(singles, s)
			if !seen[s.ServerTick] {
				seen[s.ServerTick] = true
				ticks = append(ticks, s.ServerTick)
			}
		case protocol.MsgSnapshotPart:
			_, p, err := protocol.DecodeSnapshotPart(b)
			if err != nil {
				continue
			}
			if !seen[p.Snap.ServerTick] {
				seen[p.Snap.ServerTick] = true
				ticks = append(ticks, p.Snap.ServerTick)
			}
			byTick[p.Snap.ServerTick] = append(byTick[p.Snap.ServerTick], p)
		}
	}
	// Newest tick first.
	var newest uint32
	have := false
	for _, tk := range ticks {
		if !have || int32(tk-newest) > 0 {
			newest = tk
			have = true
		}
	}
	if !have {
		return 0, nil, false
	}
	if group := byTick[newest]; len(group) > 0 {
		asm := protocol.NewSnapshotAssembler()
		var frame protocol.AssembledFrame
		var done bool
		for _, p := range group {
			frame, done = asm.PushPart(p)
		}
		if !done {
			return 0, nil, false
		}
		for _, rec := range frame.Snapshot.Entities {
			netIDs = append(netIDs, rec.NetID)
		}
		return newest, netIDs, true
	}
	for _, s := range singles {
		if s.ServerTick == newest {
			for _, rec := range s.Entities {
				netIDs = append(netIDs, rec.NetID)
			}
			return newest, netIDs, true
		}
	}
	return 0, nil, false
}

func containsID(ids []uint16, want uint16) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// TestShardedSnapshotVisibleSetEnterLeave drives an entity across the AOI
// boundary while frames are sharded (56 records > 55): entering the view
// puts its record into the assembled frame, leaving removes it, re-entering
// brings it back — the visible set is rebuilt per frame, never cached, and
// the oversized set never degrades to an empty snapshot.
func TestShardedSnapshotVisibleSetEnterLeave(t *testing.T) {
	pos := newAOIPositions()
	tx, actor, _ := startShardedAOIZone(t, pos)

	// Phase1: candidate inside the view -> present in the assembled frame.
	waitFor(t, "candidate visible", 2*time.Second, func() bool {
		_, ids, ok := latestFrame(tx.rawSince(0))
		return ok && containsID(ids, aoiCandidateID) && len(ids) == aoiStaticCount+1
	})

	// Phase2: candidate walks out of the view -> its record leaves the
	// frame; the55 in-view statics still arrive (no empty degradation).
	pos.set(aoiCandidateID, 50, 0)
	waitFor(t, "candidate left the view", 2*time.Second, func() bool {
		_, ids, ok := latestFrame(tx.rawSince(0))
		return ok && !containsID(ids, aoiCandidateID) && len(ids) == aoiStaticCount
	})

	// Phase3: candidate returns -> record re-enters the visible set.
	pos.set(aoiCandidateID, 4, 0)
	waitFor(t, "candidate re-entered", 2*time.Second, func() bool {
		_, ids, ok := latestFrame(tx.rawSince(0))
		return ok && containsID(ids, aoiCandidateID) && len(ids) == aoiStaticCount+1
	})

	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.SnapshotEncodeErrors != 0 {
		t.Fatalf("SnapshotEncodeErrors = %d, want 0", rep.SnapshotEncodeErrors)
	}
	if rep.SnapshotFramesSharded == 0 {
		t.Fatal("frames never sharded despite56 records")
	}
	t.Logf("AOI enter/leave over sharded frames: framesSharded=%d parts=%d",
		rep.SnapshotFramesSharded, rep.SnapshotPartsSent)
}

package zone

import (
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
)

// testPositions is a mutable world for the grid policy tests.
type testPositions struct {
	mu  sync.Mutex
	pos map[EntityID][2]float64
}

func newTestPositions() *testPositions {
	return &testPositions{pos: map[EntityID][2]float64{}}
}

func (w *testPositions) set(id EntityID, x, z float64) {
	w.mu.Lock()
	w.pos[id] = [2]float64{x, z}
	w.mu.Unlock()
}

func (w *testPositions) remove(id EntityID) {
	w.mu.Lock()
	delete(w.pos, id)
	w.mu.Unlock()
}

func (w *testPositions) get(id EntityID) (float64, float64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	p, ok := w.pos[id]
	return p[0], p[1], ok
}

func sortedIDs(ids []EntityID) []uint16 {
	out := make([]uint16, len(ids))
	for i, id := range ids {
		out[i] = uint16(id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TestGridAOIEnterLeaveVisibleSet: an entity crossing the view boundary
// enters and leaves the recipient's visible set.
func TestGridAOIEnterLeaveVisibleSet(t *testing.T) {
	world := newTestPositions()
	world.set(1, 0, 0)  // recipient
	world.set(2, 50, 0) // mover, out of range at first
	world.set(3, 5, 0)  // static, in range
	pol := NewGridAOI(10, 10, world.get)
	cands := []EntityID{2, 3}

	if got := sortedIDs(pol.Filter(1, cands, 1)); !equalIDs(got, []uint16{3}) {
		t.Fatalf("initial visible = %v, want [3]", got)
	}
	world.set(2, 8, 0) // enters the view square
	if got := sortedIDs(pol.Filter(1, cands, 2)); !equalIDs(got, []uint16{2, 3}) {
		t.Fatalf("after enter = %v, want [2 3]", got)
	}
	world.set(2, 15, 0) // leaves again (15 > view 10)
	if got := sortedIDs(pol.Filter(1, cands, 3)); !equalIDs(got, []uint16{3}) {
		t.Fatalf("after leave = %v, want [3]", got)
	}
	world.set(3, -12, 0) // the static one leaves too
	if got := sortedIDs(pol.Filter(1, cands, 4)); len(got) != 0 {
		t.Fatalf("all left = %v, want empty", got)
	}
}

// TestGridAOISpawnDespawn: spawning inside the view makes an entity
// visible, despawning hides it even while in range, and spawning out of
// range never shows it.
func TestGridAOISpawnDespawn(t *testing.T) {
	world := newTestPositions()
	world.set(1, 0, 0) // recipient
	pol := NewGridAOI(10, 10, world.get)
	cands := []EntityID{4, 5}

	// Neither exists yet; 5's would-be spot is out of range anyway.
	if got := sortedIDs(pol.Filter(1, cands, 1)); len(got) != 0 {
		t.Fatalf("before spawn = %v, want empty", got)
	}
	world.set(4, 3, 0) // spawn in range
	if got := sortedIDs(pol.Filter(1, cands, 2)); !equalIDs(got, []uint16{4}) {
		t.Fatalf("after spawn = %v, want [4]", got)
	}
	world.remove(4) // despawn while still in range
	if got := sortedIDs(pol.Filter(1, cands, 3)); len(got) != 0 {
		t.Fatalf("after despawn = %v, want empty", got)
	}
	world.set(5, 200, 0) // spawn far away
	if got := sortedIDs(pol.Filter(1, cands, 4)); len(got) != 0 {
		t.Fatalf("far spawn = %v, want empty", got)
	}
}

// TestGridAOIVisiblePlayerCount: exactly the in-range players are visible,
// and a vanished recipient sees nothing.
func TestGridAOIVisiblePlayerCount(t *testing.T) {
	world := newTestPositions()
	world.set(1, 0, 0) // recipient
	for id, p := range map[EntityID][2]float64{
		10: {1, 0}, 11: {2, 0}, 12: {3, 0}, // in range
		13: {40, 0}, 14: {0, 90}, // out of range
	} {
		world.set(id, p[0], p[1])
	}
	pol := NewGridAOI(10, 10, world.get)
	cands := []EntityID{10, 11, 12, 13, 14}

	got := sortedIDs(pol.Filter(1, cands, 1))
	if !equalIDs(got, []uint16{10, 11, 12}) {
		t.Fatalf("visible = %v, want [10 11 12]", got)
	}
	world.remove(1)
	if out := pol.Filter(1, cands, 2); out != nil {
		t.Fatalf("recipient gone = %v, want nil", out)
	}
}

func equalIDs(got []uint16, want []uint16) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// startAOIZone wires a zone with the given policy and record set and
// completes one handshake (entity id 7).
func startAOIZone(t *testing.T, v VisibilityPolicy, records []protocol.EntityRecord) (*Runner, *fakeTransport) {
	t.Helper()
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	g.records = records
	actor := NewActor(Config{
		ZoneID: "aoi", Verifier: acceptVerifier{}, Visibility: v,
	}, g, tx)
	tx.nowTick = actor.CurrentTick
	r := Start(tx, actor)
	t.Cleanup(r.Stop)
	c := &wireClient{t: t, f: tx}
	completeHandshake(t, tx, l, c, g, 1)
	return r, tx
}

// TestGridAOIZoneSnapshotsShrinkWireBytes runs the same world through the
// default all-visible policy and through GridAOI: the grid zone must put
// exactly the in-range players on the wire (visible player count) and its
// snapshot datagrams must be strictly smaller than the all-visible ones.
func TestGridAOIZoneSnapshotsShrinkWireBytes(t *testing.T) {
	records := []protocol.EntityRecord{
		{NetID: 90, X: 2, Z: 0},     // in
		{NetID: 91, X: -3, Z: 4},    // in
		{NetID: 92, X: 7, Z: 7},     // in
		{NetID: 93, X: 50, Z: 0},    // out
		{NetID: 94, X: 0, Z: 80},    // out
		{NetID: 95, X: -60, Z: -60}, // out
	}

	// Reference run: default all-visible policy.
	_, txAll := startAOIZone(t, nil, records)
	waitFor(t, "all-visible snapshots", 2*time.Second, func() bool {
		return len(txAll.snapshots()) >= 3
	})

	// Grid run over the same world; the recipient (entity 7) sits at origin.
	world := newTestPositions()
	world.set(7, 0, 0)
	for _, r := range records {
		world.set(EntityID(r.NetID), float64(r.X), float64(r.Z))
	}
	_, txGrid := startAOIZone(t, NewGridAOI(5, 10, world.get), records)
	waitFor(t, "grid snapshots", 2*time.Second, func() bool {
		return len(txGrid.snapshots()) >= 3
	})

	// Wire-level player count: grid snapshots carry exactly the3 in-range
	// records, the all-visible run all6.
	for _, snap := range txGrid.snapshots() {
		if got := sortedIDs(netIDs(snap)); !equalIDs(got, []uint16{90, 91, 92}) {
			t.Fatalf("grid snapshot entities = %v, want [90 91 92]", got)
		}
	}
	for _, snap := range txAll.snapshots() {
		if len(snap.Entities) != len(records) {
			t.Fatalf("all-visible snapshot has %d entities, want %d",
				len(snap.Entities), len(records))
		}
	}

	// Bytes: the largest grid snapshot is strictly smaller than the
	// smallest all-visible one (fixed layout, so size follows entity count).
	allSizes := txAll.snapshotSizes()
	gridSizes := txGrid.snapshotSizes()
	minAll := minInt(allSizes)
	maxGrid := maxInt(gridSizes)
	if maxGrid >= minAll {
		t.Fatalf("max grid snapshot %dB not < min all-visible %dB (grid=%v all=%v)",
			maxGrid, minAll, gridSizes, allSizes)
	}
	t.Logf("snapshot bytes: grid max=%dB over %d snapshots, all-visible min=%dB over %d snapshots",
		maxGrid, len(gridSizes), minAll, len(allSizes))
}

func netIDs(snap protocol.Snapshot) []EntityID {
	out := make([]EntityID, len(snap.Entities))
	for i, r := range snap.Entities {
		out[i] = EntityID(r.NetID)
	}
	return out
}

func maxInt(v []int) int {
	m := 0
	for i, n := range v {
		if i == 0 || n > m {
			m = n
		}
	}
	return m
}

func minInt(v []int) int {
	m := 0
	for i, n := range v {
		if i == 0 || n < m {
			m = n
		}
	}
	return m
}

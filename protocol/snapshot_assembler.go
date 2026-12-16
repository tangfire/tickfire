package protocol

// SnapshotAssembler reassembles sharded snapshot frames on the client side
// (wire contract: docs/ARCHITECTURE_V1.md §6/§8). One assembler per
// connection, used from the receive loop — it is not goroutine-safe.
//
// Semantics:
//   - Frames are keyed by ServerTick. A frame completes when every part
//     index [0, PartCount) has arrived; the assembled entity list is the
//     concatenation of the parts in index order (the sender's partition
//     order), with records deduplicated by NetID.
//   - Duplicate parts are counted and ignored (idempotent), and arrival
//     order does not matter: parts2,1,0 complete the same frame as0,1,2.
//   - Stale input is dropped with a counter: a part (or whole snapshot)
//     whose tick is not newer than the last completed frame, compared with
//     a signed distance so uint32 tick wraparound stays correct.
//   - An incomplete frame is evicted — reporting its never-received part
//     count — when a newer frame completes, when the pending map is full
//     (oldest evicted first), or when Expire ages it out past
//     SnapshotPartTimeoutTicks. Its records are never applied: entity state
//     converges from the next complete frame, and presence changes ride the
//     reliable event lane (SPAWN/DESPAWN), not the snapshot.
//   - A single MsgSnapshot (the <= MaxSnapshotEntities case) completes a
//     frame immediately and supersedes older pending parts.
type SnapshotAssembler struct {
	maxPending  int
	timeoutTick uint32

	completedTick uint32
	haveCompleted bool
	pending       map[uint32]*pendingFrame

	// Counters for reports/tests (single-threaded use).
	CompletedFrames  uint64 // frames applied (single or fully assembled)
	StaleDrops       uint64 // parts/snapshots not newer than the last frame
	DuplicateParts   uint64 // repeat part index for a pending frame
	ConflictingParts uint64 // malformed or disagreeing part metadata
	EvictedFrames    uint64 // incomplete frames discarded before completion
	MissingParts     uint64 // parts never received across evicted frames
}

type pendingFrame struct {
	partCount int
	parts     [][]EntityRecord // index = PartIndex; nil until received
	got       []bool
	received  int
	snap      Snapshot // fixed block from the first part seen
}

// AssembledFrame is a completed snapshot frame handed to the application.
type AssembledFrame struct {
	Snapshot Snapshot
	// Parts is how many parts the frame was assembled from (1 for an
	// unsharded MsgSnapshot).
	Parts int
}

// NewSnapshotAssembler returns an assembler with the default pending-frame
// capacity and part timeout.
func NewSnapshotAssembler() *SnapshotAssembler {
	return &SnapshotAssembler{
		maxPending:  4,
		timeoutTick: SnapshotPartTimeoutTicks,
		pending:     make(map[uint32]*pendingFrame),
	}
}

// Push accepts a whole (unsharded) MsgSnapshot and returns the completed
// frame when it is newer than the last completed one.
func (a *SnapshotAssembler) Push(s Snapshot) (AssembledFrame, bool) {
	if a.stale(s.ServerTick) {
		a.StaleDrops++
		return AssembledFrame{}, false
	}
	a.supersede(s.ServerTick)
	a.completedTick = s.ServerTick
	a.haveCompleted = true
	a.CompletedFrames++
	return AssembledFrame{Snapshot: s, Parts: 1}, true
}

// PushPart accepts one MsgSnapshotPart. It returns the completed frame once
// every part of that frame has arrived.
func (a *SnapshotAssembler) PushPart(p SnapshotPart) (AssembledFrame, bool) {
	if p.PartCount < 2 || int(p.PartIndex) >= int(p.PartCount) {
		a.ConflictingParts++
		return AssembledFrame{}, false
	}
	if a.stale(p.Snap.ServerTick) {
		a.StaleDrops++
		return AssembledFrame{}, false
	}
	f := a.pending[p.Snap.ServerTick]
	if f == nil {
		a.evictOverflow()
		f = &pendingFrame{
			partCount: int(p.PartCount),
			parts:     make([][]EntityRecord, p.PartCount),
			got:       make([]bool, p.PartCount),
			snap:      p.Snap,
		}
		a.pending[p.Snap.ServerTick] = f
	}
	if f.partCount != int(p.PartCount) {
		a.ConflictingParts++
		return AssembledFrame{}, false
	}
	idx := int(p.PartIndex)
	if f.got[idx] {
		a.DuplicateParts++
		return AssembledFrame{}, false
	}
	f.got[idx] = true
	f.parts[idx] = p.Snap.Entities
	f.received++
	if f.received < f.partCount {
		return AssembledFrame{}, false
	}
	// Concatenate in index order (partition order), dedup by NetID.
	entities := make([]EntityRecord, 0, f.partCount*MaxSnapshotEntities)
	seen := make(map[uint16]bool, f.partCount*MaxSnapshotEntities)
	for _, chunk := range f.parts {
		for _, rec := range chunk {
			if seen[rec.NetID] {
				continue
			}
			seen[rec.NetID] = true
			entities = append(entities, rec)
		}
	}
	snap := f.snap
	snap.Entities = entities
	parts := f.partCount
	delete(a.pending, p.Snap.ServerTick)
	a.supersede(p.Snap.ServerTick)
	a.completedTick = p.Snap.ServerTick
	a.haveCompleted = true
	a.CompletedFrames++
	return AssembledFrame{Snapshot: snap, Parts: parts}, true
}

// Expire drops incomplete frames older than the part timeout relative to
// nowTick (call it from the client's tick loop). Their missing parts are
// counted; their records are never applied.
func (a *SnapshotAssembler) Expire(nowTick uint32) {
	for tick, f := range a.pending {
		if int32(nowTick-tick) > int32(a.timeoutTick) {
			a.MissingParts += uint64(f.partCount - f.received)
			a.EvictedFrames++
			delete(a.pending, tick)
		}
	}
}

// PendingFrames reports how many incomplete frames are buffered.
func (a *SnapshotAssembler) PendingFrames() int { return len(a.pending) }

// stale reports whether tick is not newer than the last completed frame.
// The signed distance keeps uint32 wraparound correct.
func (a *SnapshotAssembler) stale(tick uint32) bool {
	return a.haveCompleted && int32(tick-a.completedTick) <= 0
}

// supersede evicts every incomplete frame the tick is newer than or equal
// to (they can never complete into the application after it).
func (a *SnapshotAssembler) supersede(tick uint32) {
	for old := range a.pending {
		if int32(tick-old) >= 0 {
			if f := a.pending[old]; f != nil {
				a.MissingParts += uint64(f.partCount - f.received)
			}
			a.EvictedFrames++
			delete(a.pending, old)
		}
	}
}

// evictOverflow keeps at most maxPending incomplete frames: the oldest
// (smallest tick by signed distance) is dropped first.
func (a *SnapshotAssembler) evictOverflow() {
	for len(a.pending) >= a.maxPending {
		var oldest uint32
		have := false
		for tick := range a.pending {
			if !have || int32(tick-oldest) < 0 {
				oldest = tick
				have = true
			}
		}
		if !have {
			return
		}
		if f := a.pending[oldest]; f != nil {
			a.MissingParts += uint64(f.partCount - f.received)
		}
		a.EvictedFrames++
		delete(a.pending, oldest)
	}
}

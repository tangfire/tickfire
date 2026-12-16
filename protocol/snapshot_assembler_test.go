package protocol

import "testing"

// partsFor builds the sharded parts of s (panics if s does not need sharding).
func partsFor(t *testing.T, s Snapshot) []SnapshotPart {
	t.Helper()
	chunks := PartitionEntities(s.Entities)
	if len(chunks) < 2 {
		t.Fatalf("snapshot with %d records does not shard", len(s.Entities))
	}
	out := make([]SnapshotPart, len(chunks))
	for i, chunk := range chunks {
		p := SnapshotPart{Snap: s, PartIndex: uint8(i), PartCount: uint8(len(chunks))}
		p.Snap.Entities = chunk
		out[i] = p
	}
	return out
}

// TestAssemblerFirstScreenCompletes: all parts of one frame in order yield
// exactly the sender's record list, once.
func TestAssemblerFirstScreenCompletes(t *testing.T) {
	a := NewSnapshotAssembler()
	s := sampleBudgetSnapshot(63) //55 + 8
	parts := partsFor(t, s)
	var frame AssembledFrame
	var ok bool
	for _, p := range parts {
		frame, ok = a.PushPart(p)
	}
	if !ok {
		t.Fatal("frame did not complete after all parts arrived")
	}
	if frame.Parts != len(parts) {
		t.Fatalf("Parts = %d, want %d", frame.Parts, len(parts))
	}
	if len(frame.Snapshot.Entities) != 63 {
		t.Fatalf("assembled records = %d, want63 (first screen complete)", len(frame.Snapshot.Entities))
	}
	for i := range frame.Snapshot.Entities {
		if frame.Snapshot.Entities[i] != s.Entities[i] {
			t.Fatalf("record %d mismatch: %+v", i, frame.Snapshot.Entities[i])
		}
	}
	if a.CompletedFrames != 1 || a.EvictedFrames != 0 || a.MissingParts != 0 {
		t.Fatalf("counters: completed=%d evicted=%d missing=%d",
			a.CompletedFrames, a.EvictedFrames, a.MissingParts)
	}
}

// TestAssemblerReorderedParts: parts arriving out of order complete the
// same frame with the same record order.
func TestAssemblerReorderedParts(t *testing.T) {
	a := NewSnapshotAssembler()
	s := sampleBudgetSnapshot(63)
	parts := partsFor(t, s)
	if len(parts) != 2 {
		t.Fatalf("expected2 parts, got %d", len(parts))
	}
	order := []int{1, 0}
	var frame AssembledFrame
	var ok bool
	for _, i := range order {
		frame, ok = a.PushPart(parts[i])
	}
	if !ok || len(frame.Snapshot.Entities) != 63 {
		t.Fatalf("reordered completion failed: ok=%v n=%d", ok, len(frame.Snapshot.Entities))
	}
	for i := range frame.Snapshot.Entities {
		if frame.Snapshot.Entities[i] != s.Entities[i] {
			t.Fatalf("record %d reordered by assembly", i)
		}
	}
}

// TestAssemblerDuplicateParts: a retransmitted part is idempotent — the
// frame completes once and no record is duplicated.
func TestAssemblerDuplicateParts(t *testing.T) {
	a := NewSnapshotAssembler()
	s := sampleBudgetSnapshot(60)
	parts := partsFor(t, s)
	if _, ok := a.PushPart(parts[0]); ok {
		t.Fatal("completed with one part")
	}
	if _, ok := a.PushPart(parts[0]); ok {
		t.Fatal("duplicate part completed the frame")
	}
	if a.DuplicateParts != 1 {
		t.Fatalf("DuplicateParts = %d, want1", a.DuplicateParts)
	}
	frame, ok := a.PushPart(parts[1])
	if !ok {
		t.Fatal("frame did not complete")
	}
	if len(frame.Snapshot.Entities) != 60 {
		t.Fatalf("records = %d after duplicate, want60", len(frame.Snapshot.Entities))
	}
	seen := map[uint16]bool{}
	for _, rec := range frame.Snapshot.Entities {
		if seen[rec.NetID] {
			t.Fatalf("duplicate record NetID %d", rec.NetID)
		}
		seen[rec.NetID] = true
	}
}

// TestAssemblerLostPartNeverAppliesPartial: a frame with a missing part is
// never handed to the application; the next complete frame supersedes it
// and its missing part is counted.
func TestAssemblerLostPartNeverAppliesPartial(t *testing.T) {
	a := NewSnapshotAssembler()
	s1 := sampleBudgetSnapshot(63)
	parts1 := partsFor(t, s1)
	if _, ok := a.PushPart(parts1[0]); ok {
		t.Fatal("completed with a missing part")
	}
	if a.PendingFrames() != 1 {
		t.Fatalf("pending = %d, want1", a.PendingFrames())
	}
	// Next frame (tick + 2, the snapshot interval) arrives complete; the
	// incomplete frame is superseded without ever being applied.
	s2 := s1
	s2.ServerTick = s1.ServerTick + 2
	parts2 := partsFor(t, s2)
	var frame AssembledFrame
	var ok bool
	for _, p := range parts2 {
		frame, ok = a.PushPart(p)
	}
	if !ok || len(frame.Snapshot.Entities) != 63 {
		t.Fatalf("superseding frame failed: ok=%v", ok)
	}
	if a.EvictedFrames != 1 {
		t.Fatalf("EvictedFrames = %d, want1 (the incomplete frame)", a.EvictedFrames)
	}
	if a.MissingParts != 1 {
		t.Fatalf("MissingParts = %d, want1 (part1 never arrived)", a.MissingParts)
	}
	if a.CompletedFrames != 1 {
		t.Fatalf("CompletedFrames = %d, want1 (only the complete frame)", a.CompletedFrames)
	}
	if a.PendingFrames() != 0 {
		t.Fatalf("pending = %d after completion, want0", a.PendingFrames())
	}
}

// TestAssemblerStalePartsDropped: parts of an old tick (already completed,
// or overtaken by a newer completed frame) are dropped with a counter and
// never regress the applied state — including across uint32 wraparound.
func TestAssemblerStalePartsDropped(t *testing.T) {
	a := NewSnapshotAssembler()
	s := sampleBudgetSnapshot(60)
	parts := partsFor(t, s)
	for _, p := range parts {
		a.PushPart(p)
	}
	// A late duplicate of the completed frame's part0 is stale.
	if _, ok := a.PushPart(parts[0]); ok {
		t.Fatal("stale part completed a frame")
	}
	if a.StaleDrops != 1 {
		t.Fatalf("StaleDrops = %d, want1", a.StaleDrops)
	}
	// Wraparound: completed just below MaxUint32, next fresh tick wraps to1.
	b := sampleBudgetSnapshot(60)
	b.ServerTick = ^uint32(0) - 1 // completed tick above is1200; move completion there first
	wrap := NewSnapshotAssembler()
	first := partsFor(t, b)
	for _, p := range first {
		wrap.PushPart(p)
	}
	b2 := b
	b2.ServerTick = 1 // wraps past MaxUint32
	parts2 := partsFor(t, b2)
	var ok bool
	for _, p := range parts2 {
		_, ok = wrap.PushPart(p)
	}
	if !ok {
		t.Fatal("wrapped tick treated as stale")
	}
	// Now a part from the pre-wrap tick arrives after completion: stale.
	if _, ok := wrap.PushPart(first[0]); ok {
		t.Fatal("pre-wrap part accepted after wrap completion")
	}
	if wrap.StaleDrops != 1 {
		t.Fatalf("wrap StaleDrops = %d, want1", wrap.StaleDrops)
	}
}

// TestAssemblerTimeoutExpiresMissingParts: an incomplete frame that never
// finishes is expired by Expire with its missing parts counted, and its
// records are never applied.
func TestAssemblerTimeoutExpiresMissingParts(t *testing.T) {
	a := NewSnapshotAssembler()
	s := sampleBudgetSnapshot(63)
	parts := partsFor(t, s)
	if _, ok := a.PushPart(parts[0]); ok {
		t.Fatal("completed with missing parts")
	}
	// Not yet expired at tick + timeout.
	a.Expire(s.ServerTick + SnapshotPartTimeoutTicks)
	if a.PendingFrames() != 1 {
		t.Fatalf("pending = %d before timeout, want1", a.PendingFrames())
	}
	a.Expire(s.ServerTick + SnapshotPartTimeoutTicks + 1)
	if a.PendingFrames() != 0 {
		t.Fatalf("pending = %d after timeout, want0", a.PendingFrames())
	}
	if a.EvictedFrames != 1 || a.MissingParts != 1 {
		t.Fatalf("evicted=%d missing=%d, want1/1", a.EvictedFrames, a.MissingParts)
	}
	if a.CompletedFrames != 0 {
		t.Fatalf("CompletedFrames = %d, want0 (partial frame never applied)", a.CompletedFrames)
	}
}

// TestAssemblerOversizedSetNeverEmpty: the largest realistic frame (65+
// records — beyond the old u8 single-frame limit) assembles to the full
// set, never to an empty or truncated one.
func TestAssemblerOversizedSetNeverEmpty(t *testing.T) {
	a := NewSnapshotAssembler()
	s := sampleBudgetSnapshot(120) //3 parts
	parts := partsFor(t, s)
	if len(parts) != 3 {
		t.Fatalf("parts = %d, want3", len(parts))
	}
	var frame AssembledFrame
	var ok bool
	for _, p := range parts {
		frame, ok = a.PushPart(p)
	}
	if !ok {
		t.Fatal("frame did not complete")
	}
	if len(frame.Snapshot.Entities) != 120 {
		t.Fatalf("records = %d, want120 (never degrade to empty)", len(frame.Snapshot.Entities))
	}
}

// TestAssemblerSingleSnapshotSupersedes: an unsharded MsgSnapshot completes
// immediately, drops older pending parts and is itself dropped when stale.
func TestAssemblerSingleSnapshotSupersedes(t *testing.T) {
	a := NewSnapshotAssembler()
	s1 := sampleBudgetSnapshot(63)
	parts := partsFor(t, s1)
	a.PushPart(parts[0]) // incomplete at tick1200
	if a.PendingFrames() != 1 {
		t.Fatalf("pending = %d, want1", a.PendingFrames())
	}
	whole := sampleBudgetSnapshot(10)
	whole.ServerTick = s1.ServerTick + 2
	frame, ok := a.Push(whole)
	if !ok || frame.Parts != 1 || len(frame.Snapshot.Entities) != 10 {
		t.Fatalf("single snapshot push failed: ok=%v parts=%d n=%d", ok, frame.Parts, len(frame.Snapshot.Entities))
	}
	if a.PendingFrames() != 0 || a.EvictedFrames != 1 || a.MissingParts != 1 {
		t.Fatalf("pending=%d evicted=%d missing=%d, want0/1/1",
			a.PendingFrames(), a.EvictedFrames, a.MissingParts)
	}
	// Replaying the same whole snapshot is stale.
	if _, ok := a.Push(whole); ok {
		t.Fatal("stale single snapshot accepted")
	}
	if a.StaleDrops != 1 {
		t.Fatalf("StaleDrops = %d, want1", a.StaleDrops)
	}
}

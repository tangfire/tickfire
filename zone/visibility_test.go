package zone

import (
	"testing"
	"time"
)

// hideOne hides one fixed entity id and records what the policy was asked.
type hideOne struct {
	hide           EntityID
	seenRecipient  []EntityID
	seenCandidates [][]EntityID
}

func (h *hideOne) Filter(recipient EntityID, candidates []EntityID, tick uint32) []EntityID {
	h.seenRecipient = append(h.seenRecipient, recipient)
	h.seenCandidates = append(h.seenCandidates, append([]EntityID(nil), candidates...))
	out := make([]EntityID, 0, len(candidates))
	for _, id := range candidates {
		if id != h.hide {
			out = append(out, id)
		}
	}
	return out
}

// startZoneVisibility wires a zone with the given policy and completes one
// handshake.
func startZoneVisibility(t *testing.T, v VisibilityPolicy) (*fakeTransport, *fakeGame) {
	t.Helper()
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	actor := NewActor(Config{
		ZoneID: "vis", Verifier: acceptVerifier{}, Visibility: v,
	}, g, tx)
	tx.nowTick = actor.CurrentTick
	r := Start(tx, actor)
	t.Cleanup(r.Stop)
	c := &wireClient{t: t, f: tx}
	completeHandshake(t, tx, l, c, g, 1)
	return tx, g
}

// TestDefaultVisibilitySendsAllRecords: without a policy the adapter's
// records pass through untouched (the current full-snapshot behavior).
func TestDefaultVisibilitySendsAllRecords(t *testing.T) {
	tx, _ := startZoneVisibility(t, nil)
	waitFor(t, "first snapshot", 2*time.Second, func() bool {
		return len(tx.snapshots()) > 0
	})
	for _, snap := range tx.snapshots() {
		if len(snap.Entities) != 1 {
			t.Fatalf("default policy snapshot has %d entities, want 1", len(snap.Entities))
		}
	}
}

// TestVisibilityPolicyFiltersSnapshotRecords: a custom policy narrows the
// snapshot to what the recipient may see and receives the recipient id and
// the adapter's candidates.
func TestVisibilityPolicyFiltersSnapshotRecords(t *testing.T) {
	pol := &hideOne{hide: 99}
	tx, _ := startZoneVisibility(t, pol)
	waitFor(t, "first filtered snapshot", 2*time.Second, func() bool {
		return len(tx.snapshots()) > 0
	})
	for _, snap := range tx.snapshots() {
		if len(snap.Entities) != 0 {
			t.Fatalf("filtered snapshot has %d entities, want 0", len(snap.Entities))
		}
	}
	if len(pol.seenRecipient) == 0 {
		t.Fatal("policy never called")
	}
	// The joined entity id (fakeGame hands out7 first) is the recipient.
	if pol.seenRecipient[0] != 7 {
		t.Fatalf("recipient = %d, want 7", pol.seenRecipient[0])
	}
	found := false
	for _, cands := range pol.seenCandidates {
		for _, id := range cands {
			if id == 99 {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("policy never saw the adapter's candidate (99)")
	}
}

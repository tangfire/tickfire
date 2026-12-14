package zone

import (
	"testing"
	"time"
)

// TestPerClientTrafficStats: every session publishes its in/out bytes and
// accepted input count through metrics (contract section 9: per-client
// input and snapshot bytes). Auth is excluded (pre-session).
func TestPerClientTrafficStats(t *testing.T) {
	_, _, actor, _, _, c := startWiredZone(t)

	waitFor(t, "traffic entry", 2*time.Second, func() bool {
		return len(actor.Metrics().Snapshot(16*time.Millisecond).SessionTraffic) > 0
	})

	// One input, then wait until it is accepted before sending the next
	// (the mailbox is latest-wins, so back-to-back pushes could overwrite).
	c.inputBatch(actor.CurrentTick()+6, 0)
	waitFor(t, "first input accepted", 2*time.Second, func() bool {
		return actor.Metrics().Snapshot(16*time.Millisecond).InputsAccepted >= 1
	})
	c.inputBatch(actor.CurrentTick()+7, 0)
	waitFor(t, "second input accepted", 2*time.Second, func() bool {
		return actor.Metrics().Snapshot(16*time.Millisecond).InputsAccepted >= 2
	})
	// Let a tick publish the refreshed traffic snapshot.
	time.Sleep(50 * time.Millisecond)

	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if len(rep.SessionTraffic) != 1 {
		t.Fatalf("SessionTraffic len = %d, want 1", len(rep.SessionTraffic))
	}
	st := rep.SessionTraffic[0]
	if st.ID != c.session {
		t.Fatalf("traffic id = %d, want session %d", st.ID, c.session)
	}
	if st.BytesIn == 0 {
		t.Fatal("BytesIn = 0 (ready/input datagrams must be attributed)")
	}
	if st.BytesOut == 0 {
		t.Fatal("BytesOut = 0 (WELCOME/snapshot datagrams must be attributed)")
	}
	if st.InputsAccepted < 2 {
		t.Fatalf("InputsAccepted = %d, want >= 2", st.InputsAccepted)
	}
	t.Logf("session %d: in=%d B out=%d B inputs=%d",
		st.ID, st.BytesIn, st.BytesOut, st.InputsAccepted)
}

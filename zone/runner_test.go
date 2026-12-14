package zone

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

// noopGame is the smallest possible Game for lifecycle tests.
type noopGame struct{}

func (noopGame) Join(tick uint32, who Identity) (EntityID, bool) { return 1, true }
func (noopGame) Leave(e EntityID, reason uint8)                  {}
func (noopGame) Step(tick uint32, in map[EntityID]protocol.Input, rw map[EntityID]RewindParams) {
}
func (noopGame) DrainEvents() []protocol.Event { return nil }
func (noopGame) OwnState(e EntityID, tick uint32) (protocol.OwnState, bool) {
	return protocol.OwnState{}, false
}
func (noopGame) EntityRecords(e EntityID) []protocol.EntityRecord { return nil }

// waitGoroutinesLE polls until the goroutine count drops to want (goroutines
// from other tests may linger briefly).
func waitGoroutinesLE(t *testing.T, want int, timeout time.Duration) int {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if n := runtime.NumGoroutine(); n <= want {
			return n
		}
		time.Sleep(10 * time.Millisecond)
	}
	return runtime.NumGoroutine()
}

// TestRunnerStopJoinsGoroutinesAndReleasesPort is the shutdown contract of
// contract §10: after Stop, the actor loop and the blocked reader have both
// exited and the UDP port can be bound again.
func TestRunnerStopJoinsGoroutinesAndReleasesPort(t *testing.T) {
	before := runtime.NumGoroutine()

	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := tx.LocalAddr().String()
	actor := NewActor(Config{ZoneID: "life"}, noopGame{}, tx)
	r := Start(tx, actor)

	// Let both goroutines start; the reader parks inside ReadDatagram with
	// no traffic — Stop must wake it.
	time.Sleep(50 * time.Millisecond)

	r.Stop()

	if n := waitGoroutinesLE(t, before, 3*time.Second); n > before {
		t.Fatalf("goroutines after Stop = %d, want <= %d (reader/actor leaked)", n, before)
	}

	// The port must be free again: re-binding the same address has to work.
	tx2, err := transport.ListenUDP(addr)
	if err != nil {
		t.Fatalf("port %s not released after Stop: %v", addr, err)
	}
	_ = tx2.Close()
}

// TestRunnerStopIsIdempotent: repeated and concurrent Stops all return and
// none panics (single close, shared join point).
func TestRunnerStopIsIdempotent(t *testing.T) {
	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	actor := NewActor(Config{ZoneID: "idem"}, noopGame{}, tx)
	r := Start(tx, actor)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.Stop()
		}()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent Stop calls did not return")
	}
	r.Stop() // still fine after everyone else
}

// TestRunnerStopWakesBlockedReaderWithoutTraffic: with zero packets the
// reader is parked in the blocking UDP read; Stop must still complete fast.
func TestRunnerStopWakesBlockedReaderWithoutTraffic(t *testing.T) {
	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	actor := NewActor(Config{ZoneID: "wake"}, noopGame{}, tx)
	r := Start(tx, actor)

	finished := make(chan struct{})
	go func() { r.Stop(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not wake the blocked reader within 2s")
	}
}

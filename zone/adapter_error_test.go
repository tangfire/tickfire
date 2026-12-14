package zone

import (
	"runtime"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

// panickingGame fails on the first Step, like a buggy adapter would.
type panickingGame struct{ noopGame }

func (panickingGame) Step(tick uint32, in map[EntityID]protocol.Input,
	rw map[EntityID]RewindParams) {
	panic("sim exploded")
}

// TestAdapterPanicStopsZoneSafely is the fatal-error contract (section 5):
// an adapter panic is recovered at the tick boundary, counted, logged and
// stops only this zone's loop — the process survives, and the Runner tears
// down the reader and transport so goroutines and the port are released.
func TestAdapterPanicStopsZoneSafely(t *testing.T) {
	before := runtime.NumGoroutine()

	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := tx.LocalAddr().String()
	actor := NewActor(Config{ZoneID: "boom"}, panickingGame{}, tx)
	r := Start(tx, actor)

	// The first tick (~16.7 ms) panics inside Step.
	select {
	case <-actor.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("tick loop did not stop after the adapter panic")
	}

	rep := actor.Metrics().Snapshot(16 * time.Millisecond)
	if rep.AdapterPanics != 1 {
		t.Fatalf("AdapterPanics = %d, want 1", rep.AdapterPanics)
	}

	// The Runner watcher must have shut the reader down too: goroutines
	// return to baseline and the port is free.
	if n := waitGoroutinesLE(t, before, 3*time.Second); n > before {
		t.Fatalf("goroutines after fatal zone error = %d, want <= %d", n, before)
	}
	tx2, err := transport.ListenUDP(addr)
	if err != nil {
		t.Fatalf("port %s not released after fatal zone error: %v", addr, err)
	}
	_ = tx2.Close()

	// Stop remains a safe join after the automatic teardown.
	r.Stop()
}

// TestDoneClosesOnNormalStop: Done is the single exit signal whether the
// loop ends through Stop or through a fatal error.
func TestDoneClosesOnNormalStop(t *testing.T) {
	tx, err := transport.ListenUDP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	actor := NewActor(Config{ZoneID: "done"}, noopGame{}, tx)
	r := Start(tx, actor)
	r.Stop()
	select {
	case <-actor.Done():
	case <-time.After(time.Second):
		t.Fatal("Done not closed after Stop")
	}
}

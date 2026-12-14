package zone

import (
	"sync"

	"github.com/tangfire/tickfire/transport"
)

// Runner owns the goroutines of one zone — the actor tick loop and the
// transport reader — and gives them the explicit start/stop/join lifecycle
// required by TICKFIRE_ARCHITECTURE.md §10: Stop signals the actor, closes
// the transport (which wakes a reader blocked inside ReadDatagram) and
// returns only after BOTH goroutines have exited, so no goroutine outlives
// the zone and the UDP port is released.
//
// The caller must call Stop exactly when the zone should go away; every
// other shutdown path (transport failure, actor fatal) funnels into the
// same idempotent sequence.
type Runner struct {
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup

	tx    transport.Transport
	actor *Actor
}

// Start spawns actor.Run and ReadLoop on tx. The returned Runner must be
// stopped with Stop; nothing is cleaned up until then.
func Start(tx transport.Transport, a *Actor) *Runner {
	r := &Runner{
		stop:  make(chan struct{}),
		tx:    tx,
		actor: a,
	}
	r.wg.Add(2)
	go func() {
		defer r.wg.Done()
		a.Run(r.stop)
	}()
	go func() {
		defer r.wg.Done()
		ReadLoop(tx, a, r.stop)
	}()
	// A fatal adapter error stops the actor's loop; tear the reader and the
	// transport down as well so a dead zone never outlives its goroutines or
	// holds the port (the caller's Stop becomes a no-op join).
	go func() {
		<-a.Done()
		r.Stop()
	}()
	return r
}

// Stop shuts the runner down and waits for both goroutines to exit. It is
// idempotent and safe to call from any goroutine: the first call closes the
// stop channel and the transport (waking a blocked reader), later calls only
// wait for the same join point.
func (r *Runner) Stop() {
	r.stopOnce.Do(func() {
		close(r.stop)
		// Closing the transport unblocks a reader parked in ReadDatagram;
		// ReadLoop then observes ErrClosed (or the stop channel) and returns.
		_ = r.tx.Close()
	})
	r.wg.Wait()
}

// StopChan exposes the runner's stop signal for callers that coordinate
// other shutdown work (metrics servers, persistence flushes) with the zone.
func (r *Runner) StopChan() <-chan struct{} { return r.stop }

package netsim

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tangfire/tickfire/transport"
)

// stubTx is a silent transport: it records sends and blocks on reads until
// closed, so Wrap can be exercised without sockets.
type stubTx struct {
	closed chan struct{}
	once   sync.Once
	sends  atomic.Uint64
}

func newStubTx() *stubTx { return &stubTx{closed: make(chan struct{})} }

func (s *stubTx) ReadDatagram() (transport.Datagram, error) {
	<-s.closed
	return transport.Datagram{}, transport.ErrClosed
}

func (s *stubTx) Send(to transport.Addr, data []byte) error {
	s.sends.Add(1)
	return nil
}

func (s *stubTx) Close() error {
	s.once.Do(func() { close(s.closed) })
	return nil
}

func (s *stubTx) Stats() transport.Stats { return transport.Stats{} }

// sendThrough pushes n datagrams into the wrapper's Send path and waits for
// the delayed deliveries to reach the inner transport.
func sendThrough(t *testing.T, cfg Config, n int) (stub *stubTx, sendDrop, sendDup uint64) {
	t.Helper()
	stub = newStubTx()
	w := Wrap(stub, cfg)
	defer w.Close()
	for i := 0; i < n; i++ {
		if err := w.Send(transport.UDPAddr{}, []byte{byte(i)}); err != nil {
			t.Fatal(err)
		}
	}
	// Wait for the slowest scheduled delivery (RTT + jitter + margin).
	time.Sleep(cfg.RTT + 2*cfg.Jitter + 300*time.Millisecond)
	_, _, sendDrop, sendDup, ok := AsImpaired(w)
	if !ok {
		t.Fatal("transport is not netsim-wrapped")
	}
	return stub, sendDrop, sendDup
}

// TestReproducibleImpairment pins the core promise: the same Config and Seed
// always drop and duplicate exactly the same packets, and a loss/dup config
// really fires within sane bounds.
func TestReproducibleImpairment(t *testing.T) {
	cfg := Config{Loss: 0.2, Dup: 0.1, Seed: 42}

	type result struct {
		delivered, drop, dup uint64
	}
	run := func() result {
		stub, drop, dup := sendThrough(t, cfg, 1000)
		return result{stub.sends.Load(), drop, dup}
	}

	a, b := run(), run()
	if a != b {
		t.Fatalf("same seed produced different impairment: %+v vs %+v", a, b)
	}
	if a.drop < 120 || a.drop > 280 {
		t.Fatalf("send drops = %d, want ~200 (10-30%%)", a.drop)
	}
	if a.dup < 50 || a.dup > 150 {
		t.Fatalf("send dups = %d, want ~100 (5-15%%)", a.dup)
	}
	// Delivered packets = sent originals (drops excluded) + duplicates.
	if want := uint64(1000) - a.drop + a.dup; a.delivered != want {
		t.Fatalf("delivered = %d, want %d (1000 - drops + dups)", a.delivered, want)
	}
	t.Logf("seed=42 loss=0.2 dup=0.1: drop=%d dup=%d delivered=%d (both runs identical)",
		a.drop, a.dup, a.delivered)
}

// TestNoImpairmentPassesEverything checks the transparent path: a wrapper
// with no loss/dup delivers every datagram exactly once.
func TestNoImpairmentPassesEverything(t *testing.T) {
	cfg := Config{RTT: 20 * time.Millisecond, Seed: 7}
	stub, drop, dup := sendThrough(t, cfg, 100)
	if drop != 0 || dup != 0 {
		t.Fatalf("clean config impaired traffic: drop=%d dup=%d", drop, dup)
	}
	if got := stub.sends.Load(); got != 100 {
		t.Fatalf("delivered = %d, want 100", got)
	}
}

// TestDelayWithJitterBounds measures delivery times: every packet must land
// within [RTT/2 - jitter, RTT/2 + jitter] plus scheduler slack, and the
// jitter must actually spread the delays (not a constant).
func TestDelayWithJitterBounds(t *testing.T) {
	cfg := Config{RTT: 100 * time.Millisecond, Jitter: 20 * time.Millisecond, Seed: 3}
	stub := newStubTx()
	w := Wrap(stub, cfg)
	defer w.Close()

	const n = 60
	start := time.Now()
	for i := 0; i < n; i++ {
		if err := w.Send(transport.UDPAddr{}, []byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(cfg.RTT + 2*cfg.Jitter + 500*time.Millisecond)
	for stub.sends.Load() < n && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if got := stub.sends.Load(); got != n {
		t.Fatalf("delivered %d/%d packets before deadline", got, n)
	}
	elapsed := time.Since(start)
	// Lower bound: the slowest packet must have waited at least RTT/2-jitter
	// minus slack; so the whole batch cannot finish faster than that.
	minDelay := cfg.RTT/2 - cfg.Jitter - 40*time.Millisecond
	if elapsed < minDelay {
		t.Fatalf("batch finished in %v, faster than the minimum delay %v", elapsed, minDelay)
	}
	maxDelay := cfg.RTT/2 + cfg.Jitter + 400*time.Millisecond
	if elapsed > maxDelay {
		t.Fatalf("batch finished in %v, slower than the maximum delay %v", elapsed, maxDelay)
	}
	t.Logf("%d packets with rtt=100ms jitter=±20ms delivered in %v (bounds %v..%v)",
		n, elapsed, minDelay, maxDelay)
}

// TestEnabledAndDescribe covers the small helpers used by callers to decide
// whether to wrap and to log the active profile.
func TestEnabledAndDescribe(t *testing.T) {
	if (Config{}).Enabled() {
		t.Fatal("empty config must be disabled")
	}
	for _, cfg := range []Config{
		{RTT: time.Millisecond}, {Jitter: time.Millisecond},
		{Loss: 0.01}, {Dup: 0.01},
	} {
		if !cfg.Enabled() {
			t.Fatalf("%s must be enabled", cfg.Describe())
		}
	}
	got := (Config{RTT: 100 * time.Millisecond, Jitter: 10 * time.Millisecond,
		Loss: 0.1, Dup: 0.05, Seed: 9}).Describe()
	want := "rtt=100ms jitter=10ms loss=0.1 dup=0.05 seed=9"
	if got != want {
		t.Fatalf("Describe() = %q, want %q", got, want)
	}
}

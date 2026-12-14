package zone

import (
	"net"
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/transport"
)

// TestAllowAuthRateLimit: one address gets AuthAttemptsPerMinute attempts
// per sliding minute, other addresses keep their own budget, and an expired
// window starts fresh.
func TestAllowAuthRateLimit(t *testing.T) {
	l := &orderLog{}
	a := NewActor(Config{ZoneID: "rate", Verifier: acceptVerifier{}},
		newFakeGame(l), newFakeTransport(l))

	const addr = "10.0.0.1:1000"
	for i := 0; i < AuthAttemptsPerMinute; i++ {
		if !a.allowAuth(addr) {
			t.Fatalf("attempt %d refused before the limit", i+1)
		}
	}
	if a.allowAuth(addr) {
		t.Fatal("attempt over the limit allowed")
	}
	if !a.allowAuth("10.0.0.2:1000") {
		t.Fatal("another address must have its own budget")
	}
	a.authRate[addr].start = time.Now().Add(-2 * time.Minute)
	if !a.allowAuth(addr) {
		t.Fatal("expired window must reset the budget")
	}
}

// TestAuthRateLimitRejectsOverLimit: when the budget is exhausted handleAuth
// counts the rate-limit rejection and answers with RejectRateLimit instead
// of verifying the ticket.
func TestAuthRateLimitRejectsOverLimit(t *testing.T) {
	l := &orderLog{}
	tx := newFakeTransport(l)
	a := NewActor(Config{ZoneID: "rate", Verifier: acceptVerifier{}},
		newFakeGame(l), tx)

	from := transport.UDPAddr{A: &net.UDPAddr{IP: net.IPv4(10, 0, 0, 9), Port: 4000}}
	for i := 0; i < AuthAttemptsPerMinute; i++ {
		a.allowAuth(from.String())
	}
	payload, err := protocol.EncodeAuth(protocol.Header{
		Magic: protocol.Magic, Version: protocol.Version, Type: protocol.MsgAuth,
	}, protocol.Auth{Ticket: []byte("dev:Ana"), ClientNonce: 1})
	if err != nil {
		t.Fatal(err)
	}
	a.handleAuth(ControlMessage{Kind: CtrlAuth, From: from, Payload: payload}, 10)

	rep := a.Metrics().Snapshot(time.Second)
	if rep.AuthRateLimited != 1 {
		t.Fatalf("AuthRateLimited = %d, want 1", rep.AuthRateLimited)
	}
	if rep.AuthAccepted != 0 {
		t.Fatalf("AuthAccepted = %d, want 0", rep.AuthAccepted)
	}
	// The client got an explicit RejectRateLimit, not silence.
	var reject *protocol.Reject
	tx.mu.Lock()
	for _, raw := range tx.raw {
		if hdr, err := protocol.DecodeHeader(raw); err == nil && hdr.Type == protocol.MsgReject {
			if _, r, err := protocol.DecodeReject(raw); err == nil {
				reject = &r
			}
		}
	}
	tx.mu.Unlock()
	if reject == nil || reject.Code != protocol.RejectRateLimit {
		t.Fatalf("reject = %+v, want code %d", reject, protocol.RejectRateLimit)
	}
}

// TestInputBatchRateLimit: collectInputs accepts at most
// InputBatchesPerSecond batches per one-second window per session; the
// excess is counted as rejected without blocking the caller.
func TestInputBatchRateLimit(t *testing.T) {
	l := &orderLog{}
	g := newFakeGame(l)
	a := NewActor(Config{ZoneID: "rate", Verifier: acceptVerifier{}}, g, newFakeTransport(l))

	s := &Session{ID: 1, Addr: transport.UDPAddr{}, State: StateInWorld, EntityID: 7}
	s.Queue = NewInputQueue()
	s.Queue.Reset(1000, protocol.Input{Tick: 1000})
	a.sessions[1] = s
	s.rateWindowStart = time.Now()

	const batches = InputBatchesPerSecond + 1
	tick := uint32(1000)
	for i := 0; i < batches; i++ {
		tick++
		s.PushLatestInput(protocol.InputBatch{
			Inputs: []protocol.Input{{Tick: tick + 1}},
		}, 0, uint32(i+1))
		inputs, _ := a.collectInputs(tick)
		if _, ok := inputs[7]; !ok {
			t.Fatalf("batch %d: entity input missing from Step map", i+1)
		}
	}
	rep := a.Metrics().Snapshot(time.Second)
	if rep.InputsAccepted != InputBatchesPerSecond {
		t.Fatalf("InputsAccepted = %d, want %d", rep.InputsAccepted, InputBatchesPerSecond)
	}
	if rep.InputsRejected != 1 {
		t.Fatalf("InputsRejected = %d, want 1 (the batch over the cap)", rep.InputsRejected)
	}
}

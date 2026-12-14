package zone

import (
	"testing"
	"time"

	"github.com/tangfire/tickfire/protocol"
)

// TestDefaultNeutralInputBoundary: the default policy repeats the last
// movement for exactly RepeatMoveTicks of silence and zeroes it after that,
// while held buttons keep repeating (behavior preserved from the
// pre-policy implementation).
func TestDefaultNeutralInputBoundary(t *testing.T) {
	q := NewInputQueue()
	q.Reset(100, protocol.Input{})
	q.Push(protocol.Input{Tick: 101, MoveX: 100, MoveY: -50, Buttons: protocol.BtnJump}, 0, 101)
	if in := q.Take(101); in.Buttons&protocol.BtnSubstitut != 0 {
		t.Fatalf("real input marked substituted: %+v", in)
	}
	for tick := uint32(102); tick <= 101+RepeatMoveTicks; tick++ {
		in := q.Take(tick)
		if in.Buttons&protocol.BtnSubstitut == 0 {
			t.Fatalf("tick %d not marked substituted: %+v", tick, in)
		}
		if in.MoveX != 100 || in.MoveY != -50 {
			t.Fatalf("tick %d (silent %d) dropped movement: %+v", tick, tick-101, in)
		}
		if in.Buttons&protocol.BtnJump == 0 {
			t.Fatalf("tick %d dropped held button: %+v", tick, in)
		}
	}
	// One tick past the window the movement is zeroed; buttons persist.
	in := q.Take(101 + RepeatMoveTicks + 1)
	if in.MoveX != 0 || in.MoveY != 0 {
		t.Fatalf("movement not zeroed after %d silent ticks: %+v", RepeatMoveTicks, in)
	}
	if in.Buttons&protocol.BtnJump == 0 || in.Buttons&protocol.BtnSubstitut == 0 {
		t.Fatalf("buttons wrong after silence: %+v", in)
	}
	if in.Tick != 101+RepeatMoveTicks+1 {
		t.Fatalf("substituted input tick = %d, want %d", in.Tick, 101+RepeatMoveTicks+1)
	}
}

// recordingPolicy returns a distinctive input and records each call.
type recordingPolicy struct {
	calls  int
	last   protocol.Input
	tick   uint32
	silent uint32
}

func (p *recordingPolicy) Neutral(last protocol.Input, tick uint32, silent uint32) protocol.Input {
	p.calls++
	p.last, p.tick, p.silent = last, tick, silent
	return protocol.Input{MoveX: 99, Buttons: protocol.BtnPrimary}
}

// TestCustomNeutralInputPolicy: the queue applies the installed policy on
// silent ticks while owning the Tick field and the substituted marker;
// installing nil restores the default.
func TestCustomNeutralInputPolicy(t *testing.T) {
	q := NewInputQueue()
	p := &recordingPolicy{}
	q.SetNeutralPolicy(p)
	q.Reset(100, protocol.Input{})
	q.Push(protocol.Input{Tick: 101, MoveX: 7, Buttons: protocol.BtnJump}, 0, 101)
	real := q.Take(101)

	in := q.Take(102)
	if in.MoveX != 99 || in.Buttons&protocol.BtnPrimary == 0 {
		t.Fatalf("policy output not applied: %+v", in)
	}
	if in.Tick != 102 || in.Buttons&protocol.BtnSubstitut == 0 {
		t.Fatalf("queue-owned fields wrong: %+v", in)
	}
	if p.calls != 1 || p.tick != 102 || p.silent != 1 || p.last != real {
		t.Fatalf("policy call = calls %d tick %d silent %d last %+v, want 1/102/1/%+v",
			p.calls, p.tick, p.silent, p.last, real)
	}

	q.SetNeutralPolicy(nil)
	_ = q.Take(103)
	if _, ok := q.neutral.(DefaultNeutralInput); !ok {
		t.Fatalf("policy after nil reset = %T, want DefaultNeutralInput", q.neutral)
	}
}

// fixedNeutral is a distinctive policy for the Config wiring test.
type fixedNeutral struct{}

func (fixedNeutral) Neutral(protocol.Input, uint32, uint32) protocol.Input {
	return protocol.Input{MoveX: 99, Buttons: protocol.BtnPrimary}
}

// TestConfigNeutralInputReachesGame: Config.NeutralInput is installed on
// each session's queue, so silent ticks reach Step with the policy output.
func TestConfigNeutralInputReachesGame(t *testing.T) {
	l := &orderLog{}
	tx := newFakeTransport(l)
	g := newFakeGame(l)
	actor := NewActor(Config{
		ZoneID: "neutral", Verifier: acceptVerifier{}, NeutralInput: fixedNeutral{},
	}, g, tx)
	tx.nowTick = actor.CurrentTick
	r := Start(tx, actor)
	t.Cleanup(r.Stop)
	c := &wireClient{t: t, f: tx}
	completeHandshake(t, tx, l, c, g, 1)

	waitFor(t, "policy input at Step", 2*time.Second, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		in, ok := g.lastInputs[7]
		return ok && in.MoveX == 99 && in.Buttons&protocol.BtnPrimary != 0
	})
}

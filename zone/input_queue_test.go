package zone

import (
	"testing"

	"github.com/tangfire/tickfire/protocol"
)

func neutral() protocol.Input { return protocol.Input{} }

func TestInputQueueAcceptsWithinWindow(t *testing.T) {
	q := NewInputQueue()
	q.Reset(100, neutral())

	next := uint32(101)
	if r := q.Push(protocol.Input{Tick: 101, MoveX: 100}, 8, next); r != PushAccepted {
		t.Fatalf("want accepted, got %v", r)
	}
	// Duplicate copy of the same tick.
	if r := q.Push(protocol.Input{Tick: 101, MoveX: 50}, 8, next); r != PushDuplicate {
		t.Fatalf("want duplicate, got %v", r)
	}
	// First copy wins: the stored move must be 100.
	in := q.Take(101)
	if in.MoveX != 100 || in.Buttons&protocol.BtnSubstitut != 0 {
		t.Fatalf("take got %+v", in)
	}
}

func TestInputQueueRejectsTooEarly(t *testing.T) {
	q := NewInputQueue()
	q.Reset(100, neutral())
	next := uint32(101)

	// Exactly at the lead limit is accepted.
	if r := q.Push(protocol.Input{Tick: next + MaxInputLeadTicks}, 0, next); r != PushAccepted {
		t.Fatalf("at limit: want accepted, got %v", r)
	}
	// One past the limit is rejected.
	if r := q.Push(protocol.Input{Tick: next + MaxInputLeadTicks + 1}, 0, next); r != PushTooEarly {
		t.Fatalf("past limit: want too early, got %v", r)
	}
	// Far past the ring horizon is rejected too.
	if r := q.Push(protocol.Input{Tick: next + InputCapacity + 10}, 0, next); r != PushTooEarly {
		t.Fatalf("past ring: want too early, got %v", r)
	}
	_, tooEarly, _ := q.Counters()
	if tooEarly != 2 {
		t.Fatalf("tooEarly = %d", tooEarly)
	}
}

func TestInputQueueSubstitutesMissingInput(t *testing.T) {
	q := NewInputQueue()
	q.Reset(100, neutral())
	q.Push(protocol.Input{Tick: 101, MoveX: 127, MoveY: 127, Buttons: protocol.BtnJump}, 0, 101)
	if in := q.Take(101); in.Buttons&protocol.BtnJump == 0 {
		t.Fatalf("real input lost: %+v", in)
	}

	// Tick 102 never arrives: substitute the last applied input, no invented edges.
	in := q.Take(102)
	if in.Buttons&protocol.BtnSubstitut == 0 {
		t.Fatal("substituted input must carry the substituted bit")
	}
	if in.Buttons&protocol.BtnJump == 0 {
		t.Fatal("held button must be repeated through a loss")
	}
	if in.MoveX != 127 {
		t.Fatalf("movement must repeat for %d ticks, got %d", RepeatMoveTicks, in.MoveX)
	}

	// After RepeatMoveTicks without real input the movement goes to zero.
	var last protocol.Input
	for tick := uint32(103); tick <= 101+RepeatMoveTicks; tick++ {
		last = q.Take(tick)
		if last.MoveX != 127 {
			t.Fatalf("movement zeroed too early at tick %d", tick)
		}
	}
	last = q.Take(101 + RepeatMoveTicks + 1)
	if last.MoveX != 0 || last.MoveY != 0 {
		t.Fatalf("movement must be zero after %d ticks, got %+v", RepeatMoveTicks, last)
	}
	if last.Buttons&protocol.BtnJump == 0 {
		t.Fatal("buttons must be kept even when movement is zeroed")
	}

	_, _, subs := q.Counters()
	if subs != uint64(RepeatMoveTicks+1) {
		t.Fatalf("substitutions = %d", subs)
	}
}

func TestInputQueueLateInputCountedOnce(t *testing.T) {
	q := NewInputQueue()
	q.Reset(100, neutral())
	// Tick 101 is substituted because it never arrived in time.
	q.Take(101)

	// The real copy arrives afterwards: counted as late, not applied.
	if r := q.Push(protocol.Input{Tick: 101}, 0, 102); r != PushLate {
		t.Fatalf("want late, got %v", r)
	}
	// A second copy of an already-seen late tick is a duplicate.
	if r := q.Push(protocol.Input{Tick: 101}, 0, 102); r != PushDuplicate {
		t.Fatalf("want duplicate, got %v", r)
	}
	late, _, _ := q.Counters()
	if late != 1 {
		t.Fatalf("late = %d", late)
	}
	// The substituted input is what was simulated.
	if in := q.Take(101); in.Buttons&protocol.BtnSubstitut == 0 {
		t.Fatal("take after late push must keep the substitute")
	}
}

func TestInputQueueAckTick(t *testing.T) {
	q := NewInputQueue()
	q.Reset(100, neutral())
	if q.AckTick() != 100 {
		t.Fatalf("initial ack = %d", q.AckTick())
	}
	// 101 and 102 arrive, 103 missing, 104 arrived: ack stops at 102.
	q.Push(protocol.Input{Tick: 101}, 0, 101)
	q.Push(protocol.Input{Tick: 102}, 0, 101)
	q.Push(protocol.Input{Tick: 104}, 0, 101)
	if got := q.AckTick(); got != 102 {
		t.Fatalf("ack = %d, want 102", got)
	}
	// Consuming through 103 (substituted) must not unblock a stuck ack.
	q.Take(101)
	q.Take(102)
	q.Take(103)
	if got := q.AckTick(); got != 104 {
		t.Fatalf("ack after consume = %d, want 104", got)
	}
}

func TestInputQueueMasksClientButtons(t *testing.T) {
	q := NewInputQueue()
	q.Reset(0, neutral())
	// Client tries to set the substituted bit itself.
	q.Push(protocol.Input{Tick: 1, Buttons: 0xFFFF}, 0, 1)
	in := q.Take(1)
	if in.Buttons&protocol.BtnSubstitut != 0 {
		t.Fatal("client-set substituted bit must be masked on push")
	}
	if in.Buttons != protocol.ValidButtons&0xFFFF {
		t.Fatalf("buttons = %#x", in.Buttons)
	}
}

func TestInputQueueRewindParamsAndTypicalLead(t *testing.T) {
	q := NewInputQueue()
	q.Reset(0, neutral())
	// Real input with lead 5 at tick 10.
	q.Push(protocol.Input{Tick: 10}, 12, 5)
	if vo, lead := q.RewindParams(10); vo != 12 || lead != 5 {
		t.Fatalf("rewind params = %d %d", vo, lead)
	}
	// A substituted tick falls back to the last real input's params.
	q.Take(6)
	q.Take(7)
	q.Take(8)
	q.Take(9)
	q.Take(10)
	q.Take(11) // substituted
	if vo, lead := q.RewindParams(11); vo != 12 || lead != 5 {
		t.Fatalf("fallback rewind params = %d %d", vo, lead)
	}
	if got := q.TypicalLead(12); got != 5 {
		t.Fatalf("typical lead = %d, want 5", got)
	}
}

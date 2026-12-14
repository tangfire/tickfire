package zone

import "github.com/tangfire/tickfire/protocol"

// Input queue constants, ported from eldmark-original scripts/server/input_queue.gd
// and scripts/shared/net/net_protocol.gd.
const (
	// InputCapacity is the ring size; larger than the acceptance window so two
	// accepted ticks never share a slot.
	InputCapacity = 64
	// MaxInputLeadTicks is how far ahead of the server tick an input may arrive.
	MaxInputLeadTicks = 30
	// RepeatMoveTicks is how many ticks a substitute repeats the last movement
	// before zeroing it (a client that left silently stands still).
	RepeatMoveTicks = 6
	// LeadWindowTicks is the look-back of GetTypicalLead.
	LeadWindowTicks = 60
	// NoMargin reports "no lead data" in a snapshot.
	NoMargin int8 = -128
)

// PushResult mirrors InputQueue.PushResult.
type PushResult int

const (
	PushAccepted PushResult = iota
	PushDuplicate
	PushLate
	PushTooEarly
)

type slotState int

const (
	slotEmpty slotState = iota
	slotReceived
	slotConsumedReal
	slotSubstituted
	slotLateSeen
)

type inputSlot struct {
	tick        uint32
	state       slotState
	input       protocol.Input
	viewOffsetQ int16
	lead        int32
}

// NeutralInputPolicy synthesizes the input applied on ticks where the
// client sent nothing (contract section 4: "neutral-input policy"). The
// queue owns two fields regardless of the policy: it sets the returned
// input's Tick and always marks it with BtnSubstitut (a wire-level fact —
// the client must be able to tell synthesized inputs from real ones).
type NeutralInputPolicy interface {
	// Neutral returns the input applied on tick. last is the previously
	// applied input; silentTicks counts ticks since the last real input.
	Neutral(last protocol.Input, tick uint32, silentTicks uint32) protocol.Input
}

// DefaultNeutralInput reproduces the historical substitute behavior: repeat
// the last applied input and, after RepeatMoveTicks without a real input,
// zero the movement so a client that left silently stands still.
type DefaultNeutralInput struct{}

// Neutral implements NeutralInputPolicy.
func (DefaultNeutralInput) Neutral(last protocol.Input, _ uint32, silentTicks uint32) protocol.Input {
	in := last
	if silentTicks > RepeatMoveTicks {
		in.MoveX = 0
		in.MoveY = 0
	}
	return in
}

// InputQueue is one player's bounded tick input queue.
type InputQueue struct {
	slots [InputCapacity]inputSlot

	neutral NeutralInputPolicy

	lastConsumed       uint32
	lastRealTick       uint32
	lastApplied        protocol.Input
	lastRealViewOffset int16
	lastRealLead       int32

	minLead int8
	hasLead bool

	lateCount     uint64
	tooEarlyCount uint64
	substitutions uint64
}

// NewInputQueue returns an empty queue with the default neutral policy;
// call Reset before use.
func NewInputQueue() *InputQueue {
	return &InputQueue{neutral: DefaultNeutralInput{}}
}

// SetNeutralPolicy installs the substitute-input policy (nil restores the
// default). Call it before the queue is used.
func (q *InputQueue) SetNeutralPolicy(p NeutralInputPolicy) {
	if p == nil {
		p = DefaultNeutralInput{}
	}
	q.neutral = p
}

// Reset prepares the queue for a player spawning at spawnTick with the given
// neutral input (already quantized), zeroing counters.
func (q *InputQueue) Reset(spawnTick uint32, neutral protocol.Input) {
	for i := range q.slots {
		q.slots[i] = inputSlot{tick: ^uint32(0), state: slotEmpty}
	}
	q.lastConsumed = spawnTick
	q.lastRealTick = spawnTick
	q.lastRealViewOffset = 0
	q.lastRealLead = 0
	q.lastApplied = neutral
	q.lateCount = 0
	q.tooEarlyCount = 0
	q.substitutions = 0
	q.minLead = 0
	q.hasLead = false
}

func (q *InputQueue) slot(tick uint32) *inputSlot {
	return &q.slots[tick&(InputCapacity-1)]
}

func (q *InputQueue) noteLead(lead int32) {
	sat := lead
	if sat < -127 {
		sat = -127
	}
	if sat > 127 {
		sat = 127
	}
	if !q.hasLead || sat < int32(q.minLead) {
		q.minLead = int8(sat)
	}
	q.hasLead = true
}

// Push stores input if it falls within (lastConsumed, nextTick+MaxInputLeadTicks].
// nextTick is the tick the server will simulate next. The first copy of each
// tick wins. Buttons are masked to ValidButtons.
func (q *InputQueue) Push(in protocol.Input, viewOffsetQ int16, nextTick uint32) PushResult {
	t := in.Tick
	if t > nextTick+MaxInputLeadTicks || t > q.lastConsumed+InputCapacity {
		q.tooEarlyCount++
		q.noteLead(int32(t) - int32(nextTick))
		return PushTooEarly
	}
	s := q.slot(t)
	if t <= q.lastConsumed {
		if s.tick == t && s.state == slotSubstituted {
			s.state = slotLateSeen
			q.lateCount++
			q.noteLead(int32(t) - int32(nextTick))
			return PushLate
		}
		return PushDuplicate
	}
	if s.tick == t && s.state == slotReceived {
		return PushDuplicate
	}
	in.Buttons &= protocol.ValidButtons
	*s = inputSlot{tick: t, state: slotReceived, input: in, viewOffsetQ: viewOffsetQ, lead: int32(t) - int32(nextTick)}
	q.noteLead(int32(t) - int32(nextTick))
	return PushAccepted
}

// Take returns the input applied on tick: the real one if it arrived, otherwise
// the substitute (last applied, Substituted bit set, movement zeroed after
// RepeatMoveTicks without real inputs). Never nil; ticks must be consecutive.
func (q *InputQueue) Take(tick uint32) protocol.Input {
	s := q.slot(tick)
	var in protocol.Input
	if s.tick == tick && s.state == slotReceived {
		in = s.input
		s.state = slotConsumedReal
		q.lastRealTick = tick
		q.lastRealViewOffset = s.viewOffsetQ
		q.lastRealLead = s.lead
	} else {
		in = q.neutral.Neutral(q.lastApplied, tick, tick-q.lastRealTick)
		in.Tick = tick
		in.Buttons |= protocol.BtnSubstitut
		*s = inputSlot{tick: tick, state: slotSubstituted, input: in}
		q.substitutions++
	}
	q.lastApplied = in
	q.lastConsumed = tick
	return in
}

// AckTick is the snapshot input_ack_tick: the highest contiguous tick received
// starting from the last consumed (never stuck on a substituted input).
func (q *InputQueue) AckTick() uint32 {
	t := q.lastConsumed
	for t < q.lastConsumed+MaxInputLeadTicks {
		s := q.slot(t + 1)
		if s.tick != t+1 || s.state != slotReceived {
			break
		}
		t++
	}
	return t
}

// PopMinLead returns the minimum first-copy lead since the previous call and
// resets it; NoMargin when there is no data.
func (q *InputQueue) PopMinLead() int8 {
	if !q.hasLead {
		return NoMargin
	}
	lead := q.minLead
	q.hasLead = false
	return lead
}

// RewindParams returns (viewOffsetQ, lead) for a hit whose input is from tick,
// falling back to the last real input when that tick was substituted.
func (q *InputQueue) RewindParams(tick uint32) (int16, int32) {
	s := q.slot(tick)
	if s.tick == tick && (s.state == slotReceived || s.state == slotConsumedReal) {
		return s.viewOffsetQ, s.lead
	}
	return q.lastRealViewOffset, q.lastRealLead
}

// TypicalLead is the median first-copy lead of real inputs over the last
// LeadWindowTicks ticks (the client's usual lead, used to bound rewind).
func (q *InputQueue) TypicalLead(tick uint32) int32 {
	var leads []int32
	for age := uint32(0); age < LeadWindowTicks; age++ {
		t := tick - age
		s := q.slot(t)
		if s.tick == t && (s.state == slotReceived || s.state == slotConsumedReal) {
			leads = append(leads, s.lead)
		}
	}
	if len(leads) == 0 {
		return q.lastRealLead
	}
	// Insertion sort; the window is at most 60 entries.
	for i := 1; i < len(leads); i++ {
		v := leads[i]
		j := i - 1
		for j >= 0 && leads[j] > v {
			leads[j+1] = leads[j]
			j--
		}
		leads[j+1] = v
	}
	return leads[len(leads)/2]
}

// LastRealTick is the tick of the last real input consumed.
func (q *InputQueue) LastRealTick() uint32 { return q.lastRealTick }

// TotalSubstitutions is how many inputs were substituted since Reset.
func (q *InputQueue) TotalSubstitutions() uint64 { return q.substitutions }

// LastConsumed is the last tick consumed with Take.
func (q *InputQueue) LastConsumed() uint32 { return q.lastConsumed }

// Counters exposes the queue's counters for metrics and tests.
func (q *InputQueue) Counters() (late, tooEarly, substitutions uint64) {
	return q.lateCount, q.tooEarlyCount, q.substitutions
}

package zone

import (
	"sort"
	"sync"
	"time"
)

// Metrics collects per-zone counters and tick timing. All methods are safe for
// concurrent use: the actor writes during the tick, the HTTP handler reads.
type Metrics struct {
	mu sync.Mutex

	start time.Time

	ticks      uint64
	tickDurs   []time.Duration // ring of NON-ZERO samples (capacity TickWindow or SetTickWindow)
	tickDurIdx int
	// zeroSamples counts ticks whose measured duration was 0 because the
	// machine's clock granularity is coarser than the step (observed on this
	// Windows host: spans below ~0.1-1 ms read as 0). They are excluded from
	// percentiles and reported separately so the numbers stay honest.
	zeroSamples uint64
	lagResets   uint64
	maxLag      time.Duration
	overBudget  uint64 // ticks whose duration exceeded the interval

	snapshotsSent uint64
	// snapshotPartsSent counts MsgSnapshotPart datagrams (sharded frames).
	snapshotPartsSent uint64
	// snapshotFramesSharded counts frames that needed more than one part.
	snapshotFramesSharded uint64
	// snapshotEncodeErrors counts snapshot frames that could not be encoded
	// at all (never substituted with an empty-entity frame).
	snapshotEncodeErrors uint64
	eventsSent           uint64
	eventsDropped        uint64
	eventsAcked          uint64

	inputsAccepted         uint64
	inputsRejected         uint64
	inputMailboxOverwrites uint64

	authAccepted  uint64
	authRejected  uint64
	authRateLimit uint64

	badDatagrams   uint64
	unknownSession uint64
	controlDrops   uint64
	// controlDropsCritical counts dropped AUTH/READY/LEAVE messages (the
	// defined-fallback path in Actor.pushControl).
	controlDropsCritical uint64
	// adapterPanics counts fatal adapter panics recovered per tick.
	adapterPanics uint64
	// sessionTraffic is rebuilt every tick by the actor; readers get a slice
	// the actor never mutates in place (it swaps in a new one each tick).
	sessionTraffic []SessionTraffic
	sendErrors     uint64

	kickTimeout   uint64
	kickLoading   uint64
	kickDuplicate uint64

	sessions int
}

// TickWindow is how many tick durations are kept for percentiles.
const TickWindow = 1024

// NewMetrics starts a fresh metrics set.
func NewMetrics() *Metrics {
	return &Metrics{start: time.Now(), tickDurs: make([]time.Duration, TickWindow)}
}

// ObserveTick records one finished tick.
func (m *Metrics) ObserveTick(d time.Duration, lag time.Duration, lagReset bool, interval time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.ticks++
	if d == 0 {
		m.zeroSamples++
	} else {
		m.tickDurs[m.tickDurIdx%len(m.tickDurs)] = d
		m.tickDurIdx++
	}
	if lag > m.maxLag {
		m.maxLag = lag
	}
	if lagReset {
		m.lagResets++
	}
	if d > interval {
		m.overBudget++
	}
}

// IncX are small counter helpers.
func (m *Metrics) IncSnapshots() { m.add(&m.snapshotsSent) }

// IncSnapshotParts counts one MsgSnapshotPart datagram on the wire.
func (m *Metrics) IncSnapshotParts() { m.add(&m.snapshotPartsSent) }

// IncSnapshotFramesSharded counts snapshot frames that needed more than one
// part (records above the single-datagram budget).
func (m *Metrics) IncSnapshotFramesSharded() { m.add(&m.snapshotFramesSharded) }

// IncSnapshotEncodeErrors counts frames that could not be encoded at all.
// The actor never substitutes an empty-entity snapshot for them.
func (m *Metrics) IncSnapshotEncodeErrors()   { m.add(&m.snapshotEncodeErrors) }
func (m *Metrics) IncEventsSent()             { m.add(&m.eventsSent) }
func (m *Metrics) AddEventsDropped(n uint64)  { m.addN(&m.eventsDropped, n) }
func (m *Metrics) IncEventsAcked(n uint64)    { m.addN(&m.eventsAcked, n) }
func (m *Metrics) IncInputsAccepted(n uint64) { m.addN(&m.inputsAccepted, n) }
func (m *Metrics) IncInputsRejected(n uint64) { m.addN(&m.inputsRejected, n) }
func (m *Metrics) IncInputOverwrite(n uint64) { m.addN(&m.inputMailboxOverwrites, n) }
func (m *Metrics) IncAuthAccepted()           { m.add(&m.authAccepted) }
func (m *Metrics) IncAuthRejected()           { m.add(&m.authRejected) }
func (m *Metrics) IncAuthRateLimit()          { m.add(&m.authRateLimit) }
func (m *Metrics) IncBadDatagrams()           { m.add(&m.badDatagrams) }
func (m *Metrics) IncUnknownSession()         { m.add(&m.unknownSession) }
func (m *Metrics) IncControlDrops()           { m.add(&m.controlDrops) }

// IncControlDropsCritical counts a dropped AUTH/READY/LEAVE.
func (m *Metrics) IncControlDropsCritical() { m.add(&m.controlDropsCritical) }

// IncAdapterPanics counts a recovered adapter panic (fatal zone error).
func (m *Metrics) IncAdapterPanics() { m.add(&m.adapterPanics) }
func (m *Metrics) IncSendErrors()    { m.add(&m.sendErrors) }
func (m *Metrics) IncKickTimeout()   { m.add(&m.kickTimeout) }
func (m *Metrics) IncKickLoading()   { m.add(&m.kickLoading) }
func (m *Metrics) IncKickDuplicate() { m.add(&m.kickDuplicate) }

func (m *Metrics) add(p *uint64) { m.addN(p, 1) }

func (m *Metrics) addN(p *uint64, n uint64) {
	m.mu.Lock()
	*p += n
	m.mu.Unlock()
}

// SetSessionTraffic stores this tick's per-client traffic snapshot.
func (m *Metrics) SetSessionTraffic(list []SessionTraffic) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sessionTraffic = list
}

// SetSessions stores the current session gauge.
func (m *Metrics) SetSessions(n int) {
	m.mu.Lock()
	m.sessions = n
	m.mu.Unlock()
}

// SessionTraffic is one client's traffic and ingress as seen by the zone
// (contract section 9: per-client input and snapshot bytes). Auth datagrams
// are not attributed (they arrive before a session exists).
type SessionTraffic struct {
	ID             uint64 `json:"id"`
	BytesIn        uint64 `json:"bytes_in"`
	BytesOut       uint64 `json:"bytes_out"`
	InputsAccepted uint64 `json:"inputs_accepted"`
}

// Report is a point-in-time copy for the metrics endpoint.
type Report struct {
	Uptime  time.Duration
	Ticks   uint64
	TickP50 time.Duration
	TickP95 time.Duration
	TickP99 time.Duration
	TickMax time.Duration
	// TickSamples is how many non-zero durations the percentiles were
	// computed from (0 until the first sample).
	TickSamples            uint64
	TickZeroSamples        uint64
	LagResets              uint64
	MaxLag                 time.Duration
	TicksOverBudget        uint64
	Sessions               int
	SnapshotsSent          uint64
	SnapshotPartsSent      uint64
	SnapshotFramesSharded  uint64
	SnapshotEncodeErrors   uint64
	EventsSent             uint64
	EventsDropped          uint64
	EventsAcked            uint64
	InputsAccepted         uint64
	InputsRejected         uint64
	InputMailboxOverwrites uint64
	AuthAccepted           uint64
	AuthRejected           uint64
	AuthRateLimited        uint64
	BadDatagrams           uint64
	UnknownSession         uint64
	ControlDrops           uint64
	ControlDropsCritical   uint64
	AdapterPanics          uint64
	SessionTraffic         []SessionTraffic
	SendErrors             uint64
	KickTimeout            uint64
	KickLoading            uint64
	KickDuplicate          uint64
}

// ResetTickPercentiles clears the tick-duration ring so subsequent percentiles
// describe only samples observed after the reset (load tests use it to exclude
// the join/warm-up phase). Counters such as ticks, over-budget and lag are not
// touched.
func (m *Metrics) ResetTickPercentiles() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.tickDurs {
		m.tickDurs[i] = 0
	}
	m.tickDurIdx = 0
}

// SetTickWindow sizes the tick-duration ring and clears it, so a measurement
// window can capture EVERY non-zero sample of that window: the default
// TickWindow keeps only the most recent 1024 ticks (~17 s at 60 Hz), which
// silently turns a long window's percentiles into tail-only statistics.
// n <= 0 restores the default size. Pair it with the start of the window
// (counters are not touched).
func (m *Metrics) SetTickWindow(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n <= 0 {
		n = TickWindow
	}
	m.tickDurs = make([]time.Duration, n)
	m.tickDurIdx = 0
}

// Snapshot computes the current report including tick percentiles.
func (m *Metrics) Snapshot(interval time.Duration) Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := Report{
		Uptime: time.Since(m.start), Ticks: m.ticks,
		LagResets: m.lagResets, MaxLag: m.maxLag, TicksOverBudget: m.overBudget,
		Sessions:      m.sessions,
		SnapshotsSent: m.snapshotsSent, EventsSent: m.eventsSent,
		SnapshotPartsSent: m.snapshotPartsSent, SnapshotFramesSharded: m.snapshotFramesSharded,
		SnapshotEncodeErrors: m.snapshotEncodeErrors,
		EventsDropped:        m.eventsDropped, EventsAcked: m.eventsAcked,
		InputsAccepted: m.inputsAccepted, InputsRejected: m.inputsRejected,
		InputMailboxOverwrites: m.inputMailboxOverwrites,
		AuthAccepted:           m.authAccepted, AuthRejected: m.authRejected,
		AuthRateLimited: m.authRateLimit,
		BadDatagrams:    m.badDatagrams, UnknownSession: m.unknownSession,
		AdapterPanics: m.adapterPanics, SessionTraffic: m.sessionTraffic,
		ControlDrops: m.controlDrops, ControlDropsCritical: m.controlDropsCritical,
		SendErrors:  m.sendErrors,
		KickTimeout: m.kickTimeout, KickLoading: m.kickLoading,
		KickDuplicate: m.kickDuplicate,
	}
	r.TickZeroSamples = m.zeroSamples
	n := m.tickDurIdx
	if n > len(m.tickDurs) {
		n = len(m.tickDurs)
	}
	r.TickSamples = uint64(n)
	if n == 0 {
		return r
	}
	sample := make([]time.Duration, n)
	copy(sample, m.tickDurs[:n])
	sort.Slice(sample, func(i, j int) bool { return sample[i] < sample[j] })
	r.TickP50 = sample[n*50/100]
	r.TickP95 = sample[n*95/100]
	r.TickP99 = sample[n*99/100]
	r.TickMax = sample[n-1]
	return r
}

package zone

import (
	"errors"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/tangfire/tickfire/transport"
)

// Manager owns the lifecycle of multiple zones inside one process (contract
// section 2/3): every zone is a single-writer actor on its own transport,
// started and stopped through its Runner. Game rules stay in the Game
// implementation the caller passes in — the manager never interprets them.
//
// Topology note (recorded in architecture/IMPLEMENTATION_GAP.md): v1 gives
// each zone its own socket; a single-socket session router multiplexing many
// zones is a follow-up, not part of the manager.
type Manager struct {
	mu    sync.Mutex
	zones map[string]*ZoneHandle
	log   *slog.Logger
}

// ZoneHandle is one managed zone: the actor, its runner and its game.
type ZoneHandle struct {
	ID     string
	Actor  *Actor
	Runner *Runner
	Game   Game
}

// NewManager creates an empty manager.
func NewManager(log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	return &Manager{zones: make(map[string]*ZoneHandle), log: log}
}

// StartZone wires a zone actor on tx and starts its goroutines. The zone id
// must be unique; cfg.ZoneID is overwritten with it.
func (m *Manager) StartZone(id string, cfg Config, game Game, tx transport.Transport) (*ZoneHandle, error) {
	if id == "" {
		return nil, errors.New("zone: empty zone id")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.zones[id]; exists {
		return nil, errors.New("zone: already started: " + id)
	}
	cfg.ZoneID = id
	actor := NewActor(cfg, game, tx)
	runner := Start(tx, actor)
	h := &ZoneHandle{ID: id, Actor: actor, Runner: runner, Game: game}
	m.zones[id] = h
	m.log.Info("zone started", "zone", id)
	return h, nil
}

// Zone returns the handle from the registry, or nil.
func (m *Manager) Zone(id string) *ZoneHandle {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.zones[id]
}

// ZoneIDs lists the running zones in sorted order.
func (m *Manager) ZoneIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	ids := make([]string, 0, len(m.zones))
	for id := range m.zones {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// StopZone stops one zone (join point via Runner.Stop) and removes it from
// the registry. Stopping an unknown zone is an error.
func (m *Manager) StopZone(id string) error {
	m.mu.Lock()
	h, ok := m.zones[id]
	if ok {
		delete(m.zones, id)
	}
	m.mu.Unlock()
	if !ok {
		return errors.New("zone: not found: " + id)
	}
	h.Runner.Stop()
	m.log.Info("zone stopped", "zone", id)
	return nil
}

// StopAll stops every zone; safe to call twice.
func (m *Manager) StopAll() {
	m.mu.Lock()
	handles := make([]*ZoneHandle, 0, len(m.zones))
	for _, h := range m.zones {
		handles = append(handles, h)
	}
	m.zones = make(map[string]*ZoneHandle)
	m.mu.Unlock()
	for _, h := range handles {
		h.Runner.Stop()
		m.log.Info("zone stopped", "zone", h.ID)
	}
}

// DrainZone gracefully drains one zone (contract section 10): new joins are
// rejected with RejectFull("zone draining"), existing sessions are given
// timeout to leave on their own, then the zone is stopped. v1 does not push
// a drain notice to the sessions that are already inside (the protocol has
// no NOTICE message yet) — recorded as a gap in IMPLEMENTATION_GAP.md.
func (m *Manager) DrainZone(id string, timeout time.Duration) error {
	m.mu.Lock()
	h, ok := m.zones[id]
	m.mu.Unlock()
	if !ok {
		return errors.New("zone: not found: " + id)
	}
	h.Drain(timeout)
	// Drain stops the runner; drop the registry entry.
	m.mu.Lock()
	delete(m.zones, id)
	m.mu.Unlock()
	m.log.Info("zone drained", "zone", id, "timeout", timeout.String())
	return nil
}

// Drain marks the zone as draining, waits for the sessions to leave (or the
// timeout) and then performs a full Runner stop.
func (h *ZoneHandle) Drain(timeout time.Duration) {
	h.Actor.SetDraining(true)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if h.Actor.Metrics().Snapshot(50*time.Millisecond).Sessions == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.Runner.Stop()
}

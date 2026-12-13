// Package main is TickFire's minimal example game: dots that move on a flat
// arena. It exists to prove the zone/protocol/transport interfaces serve a
// second, non-Eldmark consumer (blueprint: two different game adapters).
package main

import (
	"math"
	"sync"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/zone"
)

// Arena half-extents of the example map.
const (
	halfX     = 10.0
	halfZ     = 10.0
	runSpeed  = 5.0
	tickDelta = 1.0 / 60.0
)

type entity struct {
	x, z   float32
	yaw    uint16
	health uint16
	name   string
}

// MoverGame is the example Game implementation.
type MoverGame struct {
	mu       sync.Mutex // only used before Run starts; the actor is the sole writer afterwards
	nextID   zone.EntityID
	entities map[zone.EntityID]*entity
	pending  []protocol.Event
}

// NewMoverGame creates an empty example world.
func NewMoverGame() *MoverGame {
	return &MoverGame{
		nextID:   1,
		entities: make(map[zone.EntityID]*entity),
	}
}

// Join places a new dot at a spawn ring position.
func (g *MoverGame) Join(tick uint32, who zone.Identity) (zone.EntityID, bool) {
	id := g.nextID
	g.nextID++
	// Spawn on a small ring so two players do not overlap exactly.
	angle := float64(id) * 2.0
	e := &entity{
		x: float32(2 * math.Cos(angle)), z: float32(2 * math.Sin(angle)),
		health: 100, name: who.CharacterName,
	}
	g.entities[id] = e
	g.pending = append(g.pending, protocol.Event{
		Tick: tick, Kind: protocol.EventSpawn, Target: uint16(id),
		Name: who.CharacterName, X: e.x, Y: 0, Z: e.z, MaxHealth: 100,
	})
	return id, true
}

// Leave removes a dot.
func (g *MoverGame) Leave(id zone.EntityID, reason uint8) {
	if _, ok := g.entities[id]; !ok {
		return
	}
	delete(g.entities, id)
	g.pending = append(g.pending, protocol.Event{
		Kind: protocol.EventDespawn, Target: uint16(id), Reason: reason,
	})
}

// Step moves every entity by its input (no physics beyond an arena clamp).
func (g *MoverGame) Step(tick uint32, inputs map[zone.EntityID]protocol.Input, _ map[zone.EntityID]zone.RewindParams) {
	for id, e := range g.entities {
		in, ok := inputs[id]
		if !ok {
			continue
		}
		mx := float64(in.MoveX) / 127
		my := float64(in.MoveY) / 127
		// Input move is relative to the camera yaw (radians).
		yaw := float64(in.Yaw) / 65536 * 2 * 3.141592653589793
		fx, fz := -math.Sin(yaw), -math.Cos(yaw)
		rx, rz := math.Cos(yaw), -math.Sin(yaw)
		vx := (rx*mx + fx*my) * runSpeed * tickDelta
		vz := (rz*mx + fz*my) * runSpeed * tickDelta
		e.x = clamp(e.x+float32(vx), -halfX, halfX)
		e.z = clamp(e.z+float32(vz), -halfZ, halfZ)
		e.yaw = in.Yaw
	}
	_ = tick
}

// DrainEvents returns and clears pending events.
func (g *MoverGame) DrainEvents() []protocol.Event {
	out := g.pending
	g.pending = nil
	return out
}

// OwnState is the dot's own snapshot state.
func (g *MoverGame) OwnState(id zone.EntityID, tick uint32) (protocol.OwnState, bool) {
	e, ok := g.entities[id]
	if !ok {
		return protocol.OwnState{}, false
	}
	return protocol.OwnState{
		X: e.x, Y: 0, Z: e.z,
		Yaw: e.yaw, Flags: protocol.StateGrounded,
		Health: e.health, MaxHealth: 100,
	}, true
}

// EntityRecords lists the other dots.
func (g *MoverGame) EntityRecords(id zone.EntityID) []protocol.EntityRecord {
	out := make([]protocol.EntityRecord, 0, len(g.entities))
	for other, e := range g.entities {
		if other == id {
			continue
		}
		out = append(out, protocol.EntityRecord{
			NetID: uint16(other), X: e.x, Y: 0, Z: e.z,
			Yaw: e.yaw, Health: e.health, Flags: protocol.EntFlagPlayer,
		})
	}
	return out
}

func clamp(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

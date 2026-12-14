// Package main is TickFire's third example: a server-authoritative
// projectile arena. Two players strafe on a flat square and shoot fast
// projectiles; hits deal chip damage, deaths respawn after a delay and the
// kill counter is exposed to tests. It exists to prove the public
// zone.Game/Runner APIs serve yet another non-Eldmark game (no Eldmark
// rules, no framework internals).
package main

import (
	"math"
	"sort"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/zone"
)

const (
	arenaHalf     = 10.0
	moveSpeed     = 6.0
	tickDelta     = 1.0 / 60.0
	projSpeed     = 30.0
	projTTL       = 90
	projRadius    = 0.8
	shootCooldown = 15
	respawnTicks  = 90
	hitDamage     = 10

	// firstProjID namespaces projectiles away from player entity ids.
	firstProjID zone.EntityID = 1000
)

type pPlayer struct {
	x, z        float32
	yaw         uint16
	health      uint16
	dead        bool
	respawnAt   uint32
	spawnX      float32
	spawnZ      float32
	prevButtons uint16
	cooldown    uint32
}

type projectile struct {
	x, z   float32
	vx, vz float32
	owner  zone.EntityID
	ttl    int
}

// ProjectileGame is the example Game implementation.
type ProjectileGame struct {
	nextID   zone.EntityID
	nextProj zone.EntityID
	players  map[zone.EntityID]*pPlayer
	order    []zone.EntityID // sorted player ids (deterministic iteration)
	projs    map[zone.EntityID]*projectile
	projOrd  []zone.EntityID // sorted projectile ids
	pending  []protocol.Event
	kills    map[zone.EntityID]int
}

// NewProjectileGame creates an empty arena.
func NewProjectileGame() *ProjectileGame {
	return &ProjectileGame{
		nextID:   1,
		nextProj: firstProjID,
		players:  make(map[zone.EntityID]*pPlayer),
		projs:    make(map[zone.EntityID]*projectile),
		kills:    make(map[zone.EntityID]int),
	}
}

// Join places player 1 on the west side facing east and player 2 opposite
// (more players alternate ends).
func (g *ProjectileGame) Join(tick uint32, who zone.Identity) (zone.EntityID, bool) {
	id := g.nextID
	g.nextID++
	p := &pPlayer{health: 100, yaw: 49152} //49152 = -90 deg: forward +X
	if int(id)%2 == 0 {
		p.x, p.z, p.yaw = 8, 0, 16384 // +90 deg: forward -X
	} else {
		p.x, p.z = -8, 0
	}
	p.spawnX, p.spawnZ = p.x, p.z
	g.players[id] = p
	g.order = append(g.order, id)
	sortIDs(g.order)
	g.pending = append(g.pending, protocol.Event{
		Tick: tick, Kind: protocol.EventSpawn, Target: uint16(id),
		Name: who.CharacterName, X: p.x, Y: 0, Z: p.z, MaxHealth: 100,
	})
	return id, true
}

// Leave removes the player and their in-flight projectiles.
func (g *ProjectileGame) Leave(id zone.EntityID, reason uint8) {
	if _, ok := g.players[id]; !ok {
		return
	}
	delete(g.players, id)
	g.order = removeFrom(g.order, id)
	for pid, pr := range g.projs {
		if pr.owner == id {
			delete(g.projs, pid)
			g.projOrd = removeFrom(g.projOrd, pid)
		}
	}
	g.pending = append(g.pending, protocol.Event{
		Kind: protocol.EventDespawn, Target: uint16(id), Reason: reason,
	})
}

// Step moves players, advances projectiles and resolves hits.
func (g *ProjectileGame) Step(tick uint32, inputs map[zone.EntityID]protocol.Input, _ map[zone.EntityID]zone.RewindParams) {
	// Players: move, then handle deaths/respawns and shooting.
	for _, id := range g.order {
		p := g.players[id]
		if p == nil {
			continue
		}
		if p.dead {
			if tick >= p.respawnAt {
				p.dead = false
				p.health = 100
				p.x, p.z = p.spawnX, p.spawnZ
				g.pending = append(g.pending, protocol.Event{
					Tick: tick, Kind: protocol.EventRespawn, Target: uint16(id),
				})
			}
			continue
		}
		in, ok := inputs[id]
		if !ok {
			continue
		}
		mx := float64(in.MoveX) / 127
		my := float64(in.MoveY) / 127
		yaw := float64(in.Yaw) / 65536 * 2 * math.Pi
		fx, fz := -math.Sin(yaw), -math.Cos(yaw)
		rx, rz := math.Cos(yaw), -math.Sin(yaw)
		vx := (rx*mx + fx*my) * moveSpeed * tickDelta
		vz := (rz*mx + fz*my) * moveSpeed * tickDelta
		p.x = clampF32(p.x+float32(vx), -arenaHalf, arenaHalf)
		p.z = clampF32(p.z+float32(vz), -arenaHalf, arenaHalf)
		p.yaw = in.Yaw

		justPressed := in.Buttons &^ p.prevButtons
		p.prevButtons = in.Buttons
		if justPressed&protocol.BtnPrimary != 0 && tick >= p.cooldown {
			// Fire a projectile from the muzzle along the facing direction.
			pid := g.nextProj
			g.nextProj++
			g.projs[pid] = &projectile{
				x: p.x + float32(fx)*0.9, z: p.z + float32(fz)*0.9,
				vx: float32(fx * projSpeed), vz: float32(fz * projSpeed),
				owner: id, ttl: projTTL,
			}
			g.projOrd = append(g.projOrd, pid)
			sortIDs(g.projOrd)
			p.cooldown = tick + shootCooldown
		}
	}

	// Projectiles: fly, expire, hit the first enemy in range.
	for _, pid := range g.projOrd {
		pr := g.projs[pid]
		if pr == nil {
			continue
		}
		pr.x += pr.vx * tickDelta
		pr.z += pr.vz * tickDelta
		pr.ttl--
		if pr.ttl <= 0 || pr.x < -arenaHalf-2 || pr.x > arenaHalf+2 ||
			pr.z < -arenaHalf-2 || pr.z > arenaHalf+2 {
			g.removeProjectile(pid)
			continue
		}
		for _, vid := range g.order {
			v := g.players[vid]
			if v == nil || v.dead || vid == pr.owner {
				continue
			}
			dx, dz := float64(pr.x-v.x), float64(pr.z-v.z)
			if dx*dx+dz*dz > projRadius*projRadius {
				continue
			}
			killed := int(v.health) <= hitDamage
			if killed {
				v.health = 0
			} else {
				v.health -= hitDamage
			}
			g.pending = append(g.pending, protocol.Event{
				Tick: tick, Kind: protocol.EventHit, Attacker: uint16(pr.owner),
				Target: uint16(vid), Amount: hitDamage,
			})
			g.removeProjectile(pid)
			if killed {
				v.dead = true
				v.respawnAt = tick + respawnTicks
				g.kills[pr.owner]++
				g.pending = append(g.pending,
					protocol.Event{Tick: tick, Kind: protocol.EventDeath, Target: uint16(vid), Killer: uint16(pr.owner)},
					protocol.Event{Tick: tick, Kind: protocol.EventKill, Target: uint16(vid), Killer: uint16(pr.owner)})
			}
			break
		}
	}
}

// Kills returns how many kills an owner has scored (tests read the arena
// state; the wire protocol carries the individual DEATH/KILL events).
func (g *ProjectileGame) Kills(id zone.EntityID) int { return g.kills[id] }

// DrainEvents returns and clears pending events.
func (g *ProjectileGame) DrainEvents() []protocol.Event {
	out := g.pending
	g.pending = nil
	return out
}

// OwnState is the shooter's own snapshot state.
func (g *ProjectileGame) OwnState(id zone.EntityID, tick uint32) (protocol.OwnState, bool) {
	p, ok := g.players[id]
	if !ok {
		return protocol.OwnState{}, false
	}
	flags := uint8(0)
	if !p.dead {
		flags |= protocol.StateGrounded
	} else {
		flags |= protocol.StateDead
	}
	return protocol.OwnState{
		X: p.x, Y: 0, Z: p.z, Yaw: p.yaw, Flags: flags,
		Health: p.health, MaxHealth: 100,
	}, true
}

// EntityRecords lists the other players and every live projectile.
func (g *ProjectileGame) EntityRecords(id zone.EntityID) []protocol.EntityRecord {
	out := make([]protocol.EntityRecord, 0, len(g.players)+len(g.projs))
	for _, other := range g.order {
		if other == id {
			continue
		}
		p := g.players[other]
		if p == nil {
			continue
		}
		out = append(out, protocol.EntityRecord{
			NetID: uint16(other), X: p.x, Y: 0, Z: p.z,
			Yaw: p.yaw, Health: p.health, Flags: protocol.EntFlagPlayer,
		})
	}
	for _, pid := range g.projOrd {
		pr := g.projs[pid]
		if pr == nil {
			continue
		}
		out = append(out, protocol.EntityRecord{
			NetID: uint16(pid), X: pr.x, Y: 0.5, Z: pr.z,
		})
	}
	return out
}

func (g *ProjectileGame) removeProjectile(id zone.EntityID) {
	if _, ok := g.projs[id]; !ok {
		return
	}
	delete(g.projs, id)
	g.projOrd = removeFrom(g.projOrd, id)
}

// removeFrom returns list without id (idempotent).
func removeFrom(list []zone.EntityID, id zone.EntityID) []zone.EntityID {
	for i, v := range list {
		if v == id {
			return append(list[:i], list[i+1:]...)
		}
	}
	return list
}

func sortIDs(list []zone.EntityID) {
	sort.Slice(list, func(i, j int) bool { return list[i] < list[j] })
}

func clampF32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

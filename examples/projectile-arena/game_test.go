package main

import (
	"testing"

	"github.com/tangfire/tickfire/protocol"
	"github.com/tangfire/tickfire/zone"
)

func input(tick uint32, yaw uint16, buttons uint16) protocol.Input {
	return protocol.Input{Tick: tick, Yaw: yaw, Buttons: buttons}
}

func spawnTwo(t *testing.T) (*ProjectileGame, zone.EntityID, zone.EntityID) {
	t.Helper()
	g := NewProjectileGame()
	a, _ := g.Join(1, zone.Identity{CharacterName: "Ana"})
	b, _ := g.Join(2, zone.Identity{CharacterName: "Boris"})
	return g, a, b
}

// TestJoinLeaveIdempotent: Join emits one SPAWN, Leave emits one DESPAWN and
// a repeated Leave is a no-op (contract section 5).
func TestJoinLeaveIdempotent(t *testing.T) {
	g := NewProjectileGame()
	id, ok := g.Join(1, zone.Identity{CharacterName: "Ana"})
	if !ok {
		t.Fatal("join refused")
	}
	evs := g.DrainEvents()
	if len(evs) != 1 || evs[0].Kind != protocol.EventSpawn || evs[0].Target != uint16(id) {
		t.Fatalf("events after join = %+v, want one SPAWN", evs)
	}
	g.Leave(id, protocol.DespawnLeave)
	g.Leave(id, protocol.DespawnLeave) // idempotent
	evs = g.DrainEvents()
	if len(evs) != 1 || evs[0].Kind != protocol.EventDespawn {
		t.Fatalf("events after double leave = %+v, want one DESPAWN", evs)
	}
	if _, ok := g.OwnState(id, 2); ok {
		t.Fatal("OwnState must report false for a removed player")
	}
}

// TestProjectileFlightAndHit: a shot from the west spawn travels to the
// opponent, deals the chip damage exactly once and disappears.
func TestProjectileFlightAndHit(t *testing.T) {
	g, a, b := spawnTwo(t)

	var hit *protocol.Event
	for tick := uint32(1); tick <= 60 && hit == nil; tick++ {
		var buttons uint16
		if tick == 1 {
			buttons = protocol.BtnPrimary
		}
		g.Step(tick, map[zone.EntityID]protocol.Input{
			a: input(tick, 49152, buttons),
		}, nil)
		for _, ev := range g.DrainEvents() {
			if ev.Kind == protocol.EventHit {
				e := ev
				hit = &e
			}
		}
	}
	if hit == nil {
		t.Fatal("no HIT within 60 ticks (projectile should reach in ~31)")
	}
	if hit.Amount != hitDamage || hit.Attacker != uint16(a) || hit.Target != uint16(b) {
		t.Fatalf("HIT = %+v, want amount=%d a=%d b=%d", hit, hitDamage, a, b)
	}
	if got := g.players[b].health; got != 100-hitDamage {
		t.Fatalf("victim health = %d, want %d", got, 100-hitDamage)
	}
	if len(g.projs) != 0 {
		t.Fatalf("projectile not consumed on hit: %d left", len(g.projs))
	}
	// Exactly one hit: further steps without new shots change nothing.
	for tick := uint32(61); tick <= 70; tick++ {
		g.Step(tick, map[zone.EntityID]protocol.Input{}, nil)
	}
	if got := g.DrainEvents(); len(got) != 0 {
		t.Fatalf("stray events after the hit: %+v", got)
	}
}

// TestDeathRespawnAndKillCounter: lethal damage emits DEATH+KILL, counts the
// kill and respawns the victim at their spawn point after the delay.
func TestDeathRespawnAndKillCounter(t *testing.T) {
	g, a, b := spawnTwo(t)
	g.players[b].health = hitDamage // next hit is lethal

	for tick := uint32(1); tick <= 60; tick++ {
		var buttons uint16
		if tick == 1 {
			buttons = protocol.BtnPrimary
		}
		g.Step(tick, map[zone.EntityID]protocol.Input{
			a: input(tick, 49152, buttons),
		}, nil)
	}
	evs := g.DrainEvents()
	var sawDeath, sawKill, sawHit bool
	for _, ev := range evs {
		switch ev.Kind {
		case protocol.EventHit:
			sawHit = true
		case protocol.EventDeath:
			sawDeath = ev.Target == uint16(b) && ev.Killer == uint16(a)
		case protocol.EventKill:
			sawKill = ev.Target == uint16(b) && ev.Killer == uint16(a)
		}
	}
	if !sawHit || !sawDeath || !sawKill {
		t.Fatalf("events = %+v, want HIT+DEATH+KILL", evs)
	}
	if g.Kills(a) != 1 || !g.players[b].dead {
		t.Fatalf("kills=%d dead=%v, want1/true", g.Kills(a), g.players[b].dead)
	}

	// Before the respawn tick nothing happens; at it the victim returns.
	respawnAt := g.players[b].respawnAt
	if respawnAt <= respawnTicks {
		t.Fatalf("respawnAt = %d, want hit tick + %d", respawnAt, respawnTicks)
	}
	for tick := uint32(61); tick < respawnAt; tick++ {
		g.Step(tick, map[zone.EntityID]protocol.Input{}, nil)
	}
	if !g.players[b].dead {
		t.Fatal("respawned early")
	}
	g.Step(respawnAt, map[zone.EntityID]protocol.Input{}, nil)
	evs = g.DrainEvents()
	found := false
	for _, ev := range evs {
		if ev.Kind == protocol.EventRespawn && ev.Target == uint16(b) {
			found = true
		}
	}
	if !found || g.players[b].dead || g.players[b].health != 100 {
		t.Fatalf("respawn: event=%v dead=%v health=%d", found,
			g.players[b].dead, g.players[b].health)
	}
	if p := g.players[b]; p.x != p.spawnX || p.z != p.spawnZ {
		t.Fatalf("respawn position = (%v,%v), want spawn", p.x, p.z)
	}
}

// TestProjectileExpiresOutOfRange: shots that hit nothing vanish at TTL or
// the arena edge without emitting anything.
func TestProjectileExpiresOutOfRange(t *testing.T) {
	g := NewProjectileGame()
	a, _ := g.Join(1, zone.Identity{CharacterName: "Ana"}) // alone: faces +X, no target
	g.DrainEvents()                                        // drop the join SPAWN
	g.Step(1, map[zone.EntityID]protocol.Input{a: input(1, 49152, protocol.BtnPrimary)}, nil)
	if len(g.projs) != 1 {
		t.Fatalf("projectiles after shot = %d, want 1", len(g.projs))
	}
	for tick := uint32(2); tick <= projTTL+5; tick++ {
		g.Step(tick, map[zone.EntityID]protocol.Input{}, nil)
	}
	if len(g.projs) != 0 {
		t.Fatalf("projectile not expired: %d left", len(g.projs))
	}
	if evs := g.DrainEvents(); len(evs) != 0 {
		t.Fatalf("stray events: %+v", evs)
	}
}

// TestEntityRecordsIncludesProjectiles: the snapshot exposes live projectiles
// so remote clients can render them.
func TestEntityRecordsIncludesProjectiles(t *testing.T) {
	g, a, b := spawnTwo(t)
	g.Step(1, map[zone.EntityID]protocol.Input{a: input(1, 49152, protocol.BtnPrimary)}, nil)
	recs := g.EntityRecords(b)
	found := false
	for _, r := range recs {
		if r.NetID >= uint16(firstProjID) {
			found = true
		}
	}
	if !found {
		t.Fatalf("records = %+v, want a projectile entry", recs)
	}
}

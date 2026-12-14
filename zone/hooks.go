package zone

// PersistenceHook receives zone lifecycle notifications so a game or a
// control-plane adapter can persist critical state (contract sections 5 and
// 7). Implementations run on the actor's tick goroutine and must not block:
// hand the work to a worker. Config.Persistence nil disables the hook.
//
// OnSessionStart fires once when READY created the entity. OnSessionEnd
// fires exactly once for such a session — before Game.Leave, carrying the
// protocol.Despawn* reason — and never for sessions that never joined.
type PersistenceHook interface {
	OnSessionStart(who Identity, entity EntityID, tick uint32)
	OnSessionEnd(who Identity, entity EntityID, reason uint8, tick uint32)
}

// ZoneAllocator decides which zone a verified identity should join
// (contract section 7). The v1 zone actor never calls it: each zone owns
// its socket and the control plane (Nakama adapter or launcher) picks the
// dial address; the interface exists so those callers share one seam.
// Implementations: StaticAllocator (dev/static config) or a
// matchmaking-backed adapter.
type ZoneAllocator interface {
	// ZoneFor returns the zone id for who; ok=false refuses the allocation.
	ZoneFor(who Identity) (string, bool)
}

// StaticAllocator assigns zones from a fixed list: an explicit ZoneID on
// the identity wins when it names a listed zone, otherwise the character
// hash-picks one (deterministic spread for dev/static configs).
type StaticAllocator struct {
	Zones []string
}

// ZoneFor implements ZoneAllocator.
func (a StaticAllocator) ZoneFor(who Identity) (string, bool) {
	if len(a.Zones) == 0 {
		return "", false
	}
	if who.ZoneID != "" {
		for _, z := range a.Zones {
			if z == who.ZoneID {
				return z, true
			}
		}
	}
	// FNV-1a over the character id: stable across restarts.
	var h uint32 = 2166136261
	for i := 0; i < len(who.CharacterID); i++ {
		h ^= uint32(who.CharacterID[i])
		h *= 16777619
	}
	return a.Zones[int(h%uint32(len(a.Zones)))], true
}

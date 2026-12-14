package zone

import "math"

// PositionProvider returns the current (x, z) of an entity in world units.
// ok=false means the entity does not exist (never spawned or despawned).
// The framework carries no world knowledge, so the game side supplies
// positions through this callback (decision DR-004).
type PositionProvider func(id EntityID) (x, z float64, ok bool)

// GridAOI is a square area-of-interest policy backed by a uniform grid
// (contract section 8). Each Filter call buckets the candidates into cells
// of cellSize, scans only the cells overlapping the recipient's view
// square, and applies an exact range test — so entering/leaving the visible
// set and spawn/despawn follow directly from the provider with no cached
// state to go stale. AllVisible remains the default; zones opt in through
// Config.Visibility.
type GridAOI struct {
	cellSize float64
	view     float64 // half-extent of the axis-aligned view square
	pos      PositionProvider
}

type gridCell struct{ cx, cz int }

type gridEntry struct {
	id   EntityID
	x, z float64
}

// NewGridAOI builds the policy. cellSize <= 0 falls back to 1; a negative
// view is clamped to 0. Pick cellSize close to view: the cell scan costs
// O((view/cellSize)^2) buckets, the exact test O(candidates in them).
func NewGridAOI(cellSize, view float64, pos PositionProvider) *GridAOI {
	if cellSize <= 0 {
		cellSize = 1
	}
	if view < 0 {
		view = 0
	}
	return &GridAOI{cellSize: cellSize, view: view, pos: pos}
}

// Filter implements VisibilityPolicy.
func (g *GridAOI) Filter(recipient EntityID, candidates []EntityID, tick uint32) []EntityID {
	rx, rz, ok := g.pos(recipient)
	if !ok {
		// The recipient itself is gone: nothing is visible to it.
		return nil
	}
	buckets := make(map[gridCell][]gridEntry, len(candidates))
	for _, id := range candidates {
		x, z, ok := g.pos(id)
		if !ok {
			continue // despawned before this snapshot
		}
		key := gridCell{cx: cellIndex(x, g.cellSize), cz: cellIndex(z, g.cellSize)}
		buckets[key] = append(buckets[key], gridEntry{id: id, x: x, z: z})
	}
	minCX, maxCX := cellIndex(rx-g.view, g.cellSize), cellIndex(rx+g.view, g.cellSize)
	minCZ, maxCZ := cellIndex(rz-g.view, g.cellSize), cellIndex(rz+g.view, g.cellSize)
	out := make([]EntityID, 0, len(candidates))
	for cz := minCZ; cz <= maxCZ; cz++ {
		for cx := minCX; cx <= maxCX; cx++ {
			for _, e := range buckets[gridCell{cx: cx, cz: cz}] {
				if math.Abs(e.x-rx) <= g.view && math.Abs(e.z-rz) <= g.view {
					out = append(out, e.id)
				}
			}
		}
	}
	return out
}

// cellIndex maps a world coordinate to a cell index (floor division that
// behaves for negatives).
func cellIndex(v, cellSize float64) int {
	return int(math.Floor(v / cellSize))
}

package zone

// VisibilityPolicy decides which entities a snapshot recipient can see
// (contract section 8). The framework default is all-visible; AOI
// implementations are supplied per zone through Config.Visibility and may
// close over game-side spatial state (the interface itself only passes
// entity ids, so a grid implementation receives a position provider from
// the game side, keeping the framework free of world knowledge).
type VisibilityPolicy interface {
	// Filter returns the subset of candidate entity ids visible to
	// recipient at tick. Implementations must not mutate the input slice.
	Filter(recipient EntityID, candidates []EntityID, tick uint32) []EntityID
}

// AllVisible is the default policy: every candidate is visible (small
// instance rooms and the current full-snapshot behavior).
type AllVisible struct{}

// Filter implements VisibilityPolicy.
func (AllVisible) Filter(recipient EntityID, candidates []EntityID, tick uint32) []EntityID {
	return candidates
}

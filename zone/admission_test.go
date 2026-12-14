package zone

import (
	"testing"
	"time"
)

// TestAdmissionVerifierAlias locks the deprecated TicketVerifier alias: both
// names must denote the same interface so pre-rename adapters compile until
// the alias is removed in v1.0 (decision DR-002).
func TestAdmissionVerifierAlias(t *testing.T) {
	var legacy TicketVerifier = acceptVerifier{}
	var current AdmissionVerifier = legacy
	who, _, err := current.Verify("dev:Ana", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if who.CharacterName == "" {
		t.Fatal("verify returned empty identity")
	}
}

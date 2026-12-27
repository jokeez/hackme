package poolfuzz

import (
	"testing"

	"hackme/internal/hunt"
)

func skipUnlessHuntCage(t *testing.T) {
	t.Helper()
	if !hunt.BubblewrapWorking() {
		t.Skip("paid Hunt replay requires a working bwrap cage")
	}
}

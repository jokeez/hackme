package hunt

import (
	"os"
	"strings"
	"sync/atomic"
)

// Production Hunt (minting hub, coordinator) and paid/CI/customer Hunt must keep
// the isolate cage on. Desk unpaid developer nodes may still opt out with
// HACKME_HUNT_ISOLATE_STRICT=0 / HACKME_HUNT_BUILD_SANDBOX=0 / HACKME_HUNT_ISOLATE_REQUIRE=0.

var productionHuntCage atomic.Bool
var forcedHuntCageDepth atomic.Int32

// ForceProductionHuntCage pins isolate + build sandbox on for this process.
// The coordinator binary calls this at startup so a loopback bind cannot opt out.
func ForceProductionHuntCage() {
	productionHuntCage.Store(true)
}

func huntMintingHub() bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv("HACKME_CHAIN_MINTING_HUB")))
	switch v {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// huntProductionCageRequired is true on the minting hub and in the coordinator process.
func huntProductionCageRequired() bool {
	return productionHuntCage.Load() || huntMintingHub()
}

// huntCageForced is true when this exec/build must stay in the bwrap cage even if
// the desk opted isolate or the build sandbox out.
func huntCageForced() bool {
	return huntProductionCageRequired() || forcedHuntCageDepth.Load() > 0
}

// withForcedHuntCage keeps isolate and the build sandbox on for paid, CI, and
// customer Hunt even when a desk node set the opt-out env vars.
func withForcedHuntCage() func() {
	forcedHuntCageDepth.Add(1)
	return func() { forcedHuntCageDepth.Add(-1) }
}

// WithForcedHuntCage is the exported worker/coordinator wrapper around withForcedHuntCage.
func WithForcedHuntCage() func() {
	return withForcedHuntCage()
}

// HuntCageOptOutAllowed reports whether this process may honor desk isolate /
// build-sandbox opt-out. Hub, coordinator, and in-flight paid/CI Hunt return false.
func HuntCageOptOutAllowed() bool {
	return !huntCageForced()
}

package hunt

import (
	"fmt"
	"strings"

	"hackme/internal/fuzzescrow"
)

// Packages returns Hunt Lite / Standard / Heavy presets (HUNT_ECONOMICS.md).
func Packages() []PackageInfo {
	return packages(true)
}

// PublicPackages returns the Hunt SKUs that unauthenticated callers may list.
// Admin-only triage SKUs such as hunt_msan stay off this list.
func PublicPackages() []PackageInfo {
	return packages(false)
}

func packages(includeAdminSKU bool) []PackageInfo {
	out := []PackageInfo{
		{
			Key:                "hunt_lite",
			Title:              "Hunt Lite",
			BudgetHMC:          20,
			BudgetShards:       1200,
			IterationsPerShard: huntIterPerShardLite,
			LocalBudgetIters:   huntLocalIterLite,
			LocalTimeLimitSec:  huntLocalSecLite,
			MinPerShard:        0.002,
			WallHours:          "6–24h",
			Summary:            fmt.Sprintf("Pool ASAN Lite · %ds leases · 96 iters/shard · profile dict · attested CLEAN ≠ CVE", PoolEngineLeaseSecLite),
			EscrowSplit:        fuzzescrow.EscrowSplit5050,
		},
		{
			Key:                "hunt_standard",
			Title:              "Hunt Standard",
			BudgetHMC:          60,
			BudgetShards:       4000,
			IterationsPerShard: huntIterPerShardStandard,
			LocalBudgetIters:   huntLocalIterStandard,
			LocalTimeLimitSec:  huntLocalSecStandard,
			MinPerShard:        0.003,
			WallHours:          "6–16h on the pool (measured Nov 2026)",
			Summary:            fmt.Sprintf("Pool ASAN Standard · %ds leases · 288 iters/shard · v210 havoc · guided corpus · CLEAN ≠ CVE", PoolEngineLeaseSecStandard),
			EscrowSplit:        fuzzescrow.EscrowSplit5050,
		},
		{
			Key:                "hunt_heavy",
			Title:              "Hunt Heavy",
			BudgetHMC:          150,
			BudgetShards:       12000,
			IterationsPerShard: huntIterPerShardHeavy,
			LocalBudgetIters:   huntLocalIterHeavy,
			LocalTimeLimitSec:  huntLocalSecHeavy,
			MinPerShard:        0.003,
			WallHours:          "~1 day on the pool (12k units)",
			Summary:            fmt.Sprintf("Pool ASAN Heavy · %ds leases · max shard depth · CLEAN ≠ CVE", PoolEngineLeaseSecHeavy),
			EscrowSplit:        fuzzescrow.EscrowSplit5050,
		},
		{
			Key:                MSANPackageKey,
			Title:              "Hunt MSAN",
			BudgetHMC:          MSANBudgetHMC,
			BudgetShards:       msanBudgetShards,
			IterationsPerShard: 1,
			LocalBudgetIters:   msanLocalIter,
			LocalTimeLimitSec:  msanLocalSec,
			MinPerShard:        0.002,
			WallHours:          "coordinator corpus replay (minutes to ~1h)",
			Summary:            "MSAN triage lane · catalog C/C++ · coordinator rebuild/replay · hits need triage · not coverage proof · CLEAN ≠ CVE · pool scheduling off",
			EscrowSplit:        fuzzescrow.EscrowSplit5050,
		},
		{
			Key:                RegressPackageKey,
			Title:              "Hunt Regression",
			BudgetHMC:          0,
			BudgetShards:       0,
			IterationsPerShard: 0,
			LocalBudgetIters:   0,
			LocalTimeLimitSec:  90,
			MinPerShard:        0,
			WallHours:          "seconds to a few minutes",
			Summary:            "Local CI replay of a frozen corpus. Fails only on a new crash-class bucket. CLEAN is a smoke of those inputs, not a proof the repository is safe.",
			EscrowSplit:        "none",
		},
		{
			Key:                HirePackageKey,
			Title:              "Harness for hire",
			BudgetHMC:          HireBudgetHMC,
			BudgetShards:       1200,
			IterationsPerShard: huntIterPerShardLite,
			LocalBudgetIters:   huntLocalIterLite,
			LocalTimeLimitSec:  huntLocalSecLite,
			MinPerShard:        0.002,
			WallHours:          "build on hub or customer node, then Hunt Lite (6–24h)",
			Summary:            fmt.Sprintf("Paid pin + one C/C++ harness + Hunt Lite · %ds leases · 20 HMC · supply LLVMFuzzerTestOneInput or name header+symbol+shape · workers get the published harness under an active lease · tree/corpus stay payer-only · not arbitrary crate compile · CLEAN ≠ CVE", PoolEngineLeaseSecLite),
			EscrowSplit:        fuzzescrow.EscrowSplit5050,
		},
		{
			Key:                DiffPackageKey,
			Title:              "Hunt Differential",
			BudgetHMC:          DiffBudgetHMC,
			BudgetShards:       8,
			IterationsPerShard: 1,
			LocalBudgetIters:   32,
			LocalTimeLimitSec:  90,
			MinPerShard:        0,
			WallHours:          "coordinator replay of ≤32 frozen inputs (seconds to a few minutes)",
			Summary:            "Paid was/became differential · same frozen corpus on two catalog builds, two harnesses, or two commit pins · two-commit orders require inputs_hex · coordinator rechecks crash-class, sanitizer, or stable output · no_divergence_on_inputs is not equivalence · not a CVE claim · pool workers do not execute this SKU",
			EscrowSplit:        fuzzescrow.EscrowSplit5050,
		},
	}
	if includeAdminSKU {
		return out
	}
	pub := make([]PackageInfo, 0, len(out))
	for _, p := range out {
		if p.Key == MSANPackageKey {
			continue
		}
		pub = append(pub, p)
	}
	return pub
}

// PackageByKey returns preset or nil.
func PackageByKey(key string) *PackageInfo {
	key = strings.TrimSpace(strings.ToLower(key))
	if key == "msan" {
		key = MSANPackageKey
	}
	for _, p := range Packages() {
		if p.Key == key {
			cp := p
			return &cp
		}
	}
	return nil
}

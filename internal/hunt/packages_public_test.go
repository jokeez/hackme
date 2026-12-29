package hunt

import "testing"

func TestPublicPackagesHidesMSAN(t *testing.T) {
	for _, p := range PublicPackages() {
		if p.Key == MSANPackageKey {
			t.Fatal("public package list must not include hunt_msan")
		}
	}
	if PackageByKey(MSANPackageKey) == nil {
		t.Fatal("admin PackageByKey must still resolve hunt_msan")
	}
	foundDiff := false
	for _, p := range PublicPackages() {
		if p.Key == DiffPackageKey {
			foundDiff = true
			if p.BudgetHMC != DiffBudgetHMC {
				t.Fatalf("hunt_diff price=%v", p.BudgetHMC)
			}
		}
	}
	if !foundDiff {
		t.Fatal("public package list must include paid hunt_diff")
	}
}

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
}

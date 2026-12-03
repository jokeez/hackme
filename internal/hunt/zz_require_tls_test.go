package hunt

// HACKME_HUNT_HARNESS_REQUIRE_TLS used to be inverted: the check read
// `falsyEnv(...) == false`, true both when unset and when set to 1, so turning the
// requirement on did nothing and only "0" — which reads like turning it off —
// enforced anything. These pin the sense so it cannot flip back unnoticed.

import "testing"

func TestHuntHarnessRequireTLSClampsHTTP(t *testing.T) {
	const httpCoord = "http://coord.internal:8080"
	const httpURL = "http://coord.internal:8080/api/fuzz/pool/hunt/harness/abc12345"

	cases := []struct {
		name       string
		requireTLS string
		wantAllow  bool
	}{
		{"unset keeps the old default: http coordinator may serve http", "", true},
		{"REQUIRE_TLS=1 refuses http even from an http coordinator", "1", false},
		{"REQUIRE_TLS=true is the same clamp", "true", false},
		{"REQUIRE_TLS=0 does not secretly enforce", "0", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HACKME_POOL_COORDINATOR_URL", httpCoord)
			t.Setenv("HACKME_COORDINATOR_URL", "")
			t.Setenv("COORD_URL", "")
			t.Setenv("HACKME_HUNT_HARNESS_ALLOW_HTTP", "")
			t.Setenv("HACKME_HUNT_HARNESS_REQUIRE_TLS", tc.requireTLS)
			if got := SafeHarnessFetchURL(httpURL); got != tc.wantAllow {
				t.Fatalf("REQUIRE_TLS=%q: SafeHarnessFetchURL = %v, want %v", tc.requireTLS, got, tc.wantAllow)
			}
		})
	}
}

// An https coordinator refuses http regardless of the knob — that rule is separate
// and must not be weakened by the fix above.
func TestHuntHarnessHTTPSCoordinatorAlwaysRefusesHTTP(t *testing.T) {
	for _, v := range []string{"", "0", "1"} {
		t.Setenv("HACKME_POOL_COORDINATOR_URL", "https://coord.example")
		t.Setenv("HACKME_COORDINATOR_URL", "")
		t.Setenv("COORD_URL", "")
		t.Setenv("HACKME_HUNT_HARNESS_ALLOW_HTTP", "1")
		t.Setenv("HACKME_HUNT_HARNESS_REQUIRE_TLS", v)
		if SafeHarnessFetchURL("http://coord.example/api/fuzz/pool/hunt/harness/abc12345") {
			t.Fatalf("REQUIRE_TLS=%q: https coordinator must never allow an http fetch", v)
		}
	}
}

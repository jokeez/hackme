package workercoord

import (
	"net/http"
	"testing"
)

// FaultTransport used to seed itself from time.Now().UnixNano() with no way to
// pin it, and two tests asserted an outcome under 20-30% injected packet loss
// with a budget of 8 attempts. That is an assertion against a coin flip: the tail
// is small but real, and TestClient_SubmitRetryDoesNotDuplicateAcceptedWork duly
// failed in CI on 2026-12-03 with "submit never accepted ... submits=2" on a
// commit that touched nothing in this package. A fixed seed makes such a test
// either always pass or always fail.

type nopRT struct{}

func (nopRT) RoundTrip(*http.Request) (*http.Response, error) { return nil, nil }

func dropSequence(seed int64, n int) []bool {
	ft := NewFaultTransport(nopRT{}, FaultConfig{DropRate: 0.5, Seed: seed})
	out := make([]bool, n)
	for i := range out {
		out[i] = ft.rng.Float64() < ft.Config.DropRate
	}
	return out
}

func TestFaultTransportSeedIsReproducible(t *testing.T) {
	a := dropSequence(0x5eed_1, 64)
	b := dropSequence(0x5eed_1, 64)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("drop %d differs between two transports with the same seed", i)
		}
	}
	c := dropSequence(0x5eed_2, 64)
	same := true
	for i := range a {
		if a[i] != c[i] {
			same = false
			break
		}
	}
	if same {
		t.Fatal("two different seeds gave the same drop sequence; the seed is not reaching the rng")
	}
}

// Seed 0 keeps the old behaviour: a soak wants a fresh sequence each run.
func TestFaultTransportUnseededStillVaries(t *testing.T) {
	a := NewFaultTransport(nopRT{}, FaultConfig{DropRate: 0.5})
	b := NewFaultTransport(nopRT{}, FaultConfig{DropRate: 0.5})
	if a.rng == b.rng {
		t.Fatal("unseeded transports share an rng")
	}
}

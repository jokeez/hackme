package main

import "testing"

func TestRedactPublicMetricsClearsMiningTargetMod(t *testing.T) {
	s := MetricsSnapshot{
		MiningRunning:        true,
		MiningAttemptsPerSec: 12.5,
		MiningTargetMod:      42,
		MiningTargetModCap:   99,
		MiningLastNonce:      7,
	}
	redactPublicMetrics(&s)
	if s.MiningTargetMod != 0 {
		t.Fatal("public /api/metrics must not publish mining_target_mod")
	}
	if !s.MiningRunning || s.MiningAttemptsPerSec != 12.5 {
		t.Fatalf("public hashrate fields should remain: running=%v aps=%v", s.MiningRunning, s.MiningAttemptsPerSec)
	}
	if s.MiningLastNonce != 0 {
		t.Fatal("mining internals should still be stripped")
	}
}

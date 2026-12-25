package lanpool

import "testing"

func TestRedactPublicNetworkStats(t *testing.T) {
	in := NetworkStatsResponse{
		ActiveRigs: []NetworkRigRow{{
			MetricsRow: MetricsRow{WorkerID: "w1", IP: "203.0.113.1"},
		}},
		TopMiners: []string{"HMC-worker-kapa-pc", "HMC-pool-slot-1"},
	}
	out := RedactPublicNetworkStats(in)
	if out.ActiveRigs[0].IP != "" {
		t.Fatalf("want redacted ip, got %q", out.ActiveRigs[0].IP)
	}
	if len(out.TopMiners) != 0 {
		t.Fatalf("public top_miners must be empty, got %v", out.TopMiners)
	}
	if out.ActiveRigs[0].WorkerID == "w1" || out.ActiveRigs[0].WorkerID != PublicWorkerPseudoKey("w1") {
		t.Fatalf("public network stats must pseudonymize worker_id, got %q", out.ActiveRigs[0].WorkerID)
	}
	if out.WorkersKeys != "pseudonym_v1" {
		t.Fatalf("workers_keys=%q", out.WorkersKeys)
	}
	again := RedactPublicNetworkStats(out)
	if again.ActiveRigs[0].WorkerID != out.ActiveRigs[0].WorkerID {
		t.Fatalf("second public redact rehashed %q to %q", out.ActiveRigs[0].WorkerID, again.ActiveRigs[0].WorkerID)
	}
}

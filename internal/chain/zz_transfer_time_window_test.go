package chain

import "testing"

func TestTransferTimestampWindowFollowsBlockTime(t *testing.T) {
	const blockTs int64 = 1_700_000_000
	txTs := blockTs - 3600
	if code, _ := transferTimestampWindow(txTs, blockTs); code != "" {
		t.Fatalf("a transfer an hour before its block must apply, got %s", code)
	}
	// The same transfer, replayed long after the block was produced.
	if code, _ := transferTimestampWindow(txTs, blockTs+3*86400); code != "tx_too_old" {
		t.Fatalf("wall clock days later must not be the apply clock, got %q", code)
	}
	if code, _ := transferTimestampWindow(blockTs+7200, blockTs); code != "tx_too_far_in_future" {
		t.Fatalf("a transfer two hours after the block must be rejected, got %q", code)
	}
}

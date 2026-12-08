package chain

import "testing"

func pt(hash string, fee uint64, recv int64) pendingTransfer {
	return pendingTransfer{hash: hash, tx: TransferTx{FeeUnits: fee}, receivedAt: recv}
}

func hashes(ps []pendingTransfer) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.hash
	}
	return out
}

func eq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestTxSetActivationDisabledByDefault(t *testing.T) {
	ResetTxSetActivationHeightForTest()
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "")
	ResetTxSetActivationHeightForTest()
	if TxSetActiveForIndex(1_000_000) {
		t.Fatal("tx set must be OFF by default at a realistic height")
	}
	if TxSetActiveForIndex(1 << 61) {
		t.Fatal("tx set must be OFF below the far-ahead sentinel")
	}
}

func TestTxSetActivationHonorsEnvHeight(t *testing.T) {
	t.Setenv("HACKME_TXSET_ACTIVATION_HEIGHT", "700000")
	ResetTxSetActivationHeightForTest()
	defer ResetTxSetActivationHeightForTest()
	if TxSetActiveForIndex(699_999) {
		t.Fatal("below activation height must be inactive")
	}
	if !TxSetActiveForIndex(700_000) {
		t.Fatal("at activation height must be active")
	}
}

func TestOrderTransfersForBlockIgnoresReceivedAt(t *testing.T) {
	// Same txs, opposite received_at order -> identical block order (fee desc, then hash asc).
	a := []pendingTransfer{
		pt("cc", 10, 1), pt("aa", 20, 2), pt("bb", 20, 3), pt("dd", 5, 4),
	}
	b := []pendingTransfer{
		pt("dd", 5, 100), pt("bb", 20, 99), pt("aa", 20, 98), pt("cc", 10, 97),
	}
	want := []string{"aa", "bb", "cc", "dd"} // fee 20 (aa<bb by hash), fee 10 (cc), fee 5 (dd)
	if got := hashes(orderTransfersForBlock(a)); !eq(got, want) {
		t.Fatalf("order a = %v, want %v", got, want)
	}
	if got := hashes(orderTransfersForBlock(b)); !eq(got, want) {
		t.Fatalf("order b = %v, want %v (received_at leaked into the order)", got, want)
	}
}

func TestTxSetMerkleRootDeterministicAndOrderSensitive(t *testing.T) {
	if txSetMerkleRoot(nil) != "" {
		t.Fatal("empty set must give empty root (stays out of the header hash)")
	}
	set := orderTransfersForBlock([]pendingTransfer{pt("aa", 20, 1), pt("bb", 20, 2), pt("cc", 10, 3)})
	r1 := txSetMerkleRoot(set)
	r2 := txSetMerkleRoot(orderTransfersForBlock([]pendingTransfer{pt("cc", 10, 9), pt("bb", 20, 8), pt("aa", 20, 7)}))
	if r1 == "" || r1 != r2 {
		t.Fatalf("root must be deterministic for the same ordered set: %q vs %q", r1, r2)
	}
	// A different member set must change the root.
	r3 := txSetMerkleRoot(orderTransfersForBlock([]pendingTransfer{pt("aa", 20, 1), pt("bb", 20, 2)}))
	if r3 == r1 {
		t.Fatal("dropping a tx must change the root")
	}
	// Odd count path (3 leaves) already exercised above; single leaf must also produce a root.
	if txSetMerkleRoot([]pendingTransfer{pt("aa", 1, 1)}) == "" {
		t.Fatal("single-tx set must have a non-empty root")
	}
}

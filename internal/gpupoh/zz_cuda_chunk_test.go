//go:build cuda

package gpupoh

import (
	"context"
	"testing"
)

// searchBlake3Device clamps count to maxBatch and never sets Scanned, so a
// request for more than 2^26 nonces used to come back "not found" having looked
// at a fraction of the range, with nothing in the result to say so. The OpenCL
// backend chunked; CUDA did not.
//
// It matters because of what the caller does with a zero Scanned: cmd/workerpoh
// falls back to "assume the whole batch was searched", so a -gpu-chunk above
// 2^26 would have the worker report hashrate for nonces it never hashed - and
// hashrate is what the pool pays on.
func TestCUDABlake3ChunkedScansTheWholeRange(t *testing.T) {
	accs, err := DiscoverAccelerators()
	if err != nil || len(accs) == 0 {
		t.Skipf("no accelerator: %v", err)
	}
	// Register cleanup for everything discovery returned, before selecting or
	// skipping: the ones not picked hold contexts and device buffers too, and the
	// skip path would otherwise leave them open for the rest of the run.
	for _, a := range accs {
		if a != nil {
			acc := a
			t.Cleanup(func() { _ = acc.Close() })
		}
	}
	var cuda *cudaAccel
	for _, a := range accs {
		if c, ok := a.(*cudaAccel); ok && c.haveB3 {
			cuda = c
			break
		}
	}
	if cuda == nil {
		t.Skip("no CUDA accelerator with a Blake3 device kernel")
	}

	// Four chunks' worth, and a modulus far above the range so nothing is found
	// and the scan cannot stop early.
	const count = uint64(maxBatch) * 4
	req := SearchRequest{
		Base: 1, Count: count, Mod: 1 << 50,
		FormulaVersion: 3,
		PrevHash:       "00",
		MinerAddress:   "HMC-chunk-test",
	}
	// Through the public entry point, which is what cmd/workerpoh calls: testing
	// searchBlake3Chunked directly would pass even if nothing were wired to it.
	res, err := cuda.SearchPoHCollect(context.Background(), req)
	if err != nil {
		t.Fatalf("SearchPoHCollect: %v", err)
	}
	if res.Scanned != count {
		t.Fatalf("Scanned = %d, want %d: a larger request must be walked in chunks, not clamped to one", res.Scanned, count)
	}
	if res.Found {
		t.Fatalf("found a nonce for mod 2^50 in %d tries, which should be impossible", count)
	}

	// The unchunked path is what the fix routes around: pinned here so the
	// difference cannot quietly disappear.
	one, err := cuda.searchBlake3Device(context.Background(), req)
	if err != nil {
		t.Fatalf("searchBlake3Device: %v", err)
	}
	if one.Scanned != 0 {
		t.Logf("searchBlake3Device now reports Scanned=%d; the chunker above is then redundant", one.Scanned)
	}
}

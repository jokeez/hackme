package sandbox

import (
	"context"
	_ "embed"
	"encoding/hex"
	"testing"
)

//go:embed testdata/check_bytes.wasm
var powerCheckWasm []byte

func BenchmarkInvokeCheckFresh(b *testing.B) {
	ctx := context.Background()
	in := []byte("hello-dig-input-0001")
	if _, err := InvokeCheckOutcomeInput(ctx, powerCheckWasm, in); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := InvokeCheckOutcomeInput(ctx, powerCheckWasm, in); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkInvokeCheckSession(b *testing.B) {
	ctx := context.Background()
	sess, err := OpenCheckSession(ctx, powerCheckWasm)
	if err != nil {
		b.Fatal(err)
	}
	defer sess.Close()
	in := []byte("hello-dig-input-0001")
	if _, err := sess.OutcomeInput(ctx, in); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := sess.OutcomeInput(ctx, in); err != nil {
			b.Fatal(err)
		}
	}
}

func TestCheckSessionGateWithoutMemory(t *testing.T) {
	raw, err := hex.DecodeString(MinimalGateWasmHex)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sess, err := OpenCheckSession(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	fresh, err := InvokeCheckOutcome(ctx, raw, 7)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		got, err := sess.Outcome(ctx, 7)
		if err != nil {
			t.Fatal(err)
		}
		if got.OK != fresh.OK {
			t.Fatalf("gate session %v fresh %v", got.OK, fresh.OK)
		}
	}
}

func TestCheckSessionMatchesFresh(t *testing.T) {
	ctx := context.Background()
	sess, err := OpenCheckSession(ctx, powerCheckWasm)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	inputs := [][]byte{
		[]byte("a"),
		[]byte("hello-dig-input-0001"),
		{0, 1, 2, 3, 4, 5, 6, 7, 8, 9},
	}
	for _, in := range inputs {
		fresh, err := InvokeCheckOutcomeInput(ctx, powerCheckWasm, in)
		if err != nil {
			t.Fatal(err)
		}
		for n := 0; n < 64; n++ {
			got, err := sess.OutcomeInput(ctx, in)
			if err != nil {
				t.Fatalf("call %d: %v", n, err)
			}
			if got.OK != fresh.OK {
				t.Fatalf("mismatch after %d calls %q fresh %v session %v", n, in, fresh.OK, got.OK)
			}
		}
	}
}

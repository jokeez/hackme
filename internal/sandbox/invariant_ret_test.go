package sandbox

import (
	"context"
	"encoding/hex"
	"testing"
)

func TestCheckOutcomePreservesMalformedReturn(t *testing.T) {
	raw, err := hex.DecodeString("0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041020b")
	if err != nil {
		t.Fatal(err)
	}
	out, err := InvokeCheckOutcome(context.Background(), raw, 1)
	if err != nil {
		t.Fatal(err)
	}
	if out.CheckI32() != 2 {
		t.Fatalf("raw return=%d want 2 (OK=%v Ret=%d)", out.CheckI32(), out.OK, out.Ret)
	}
	if !out.OK {
		t.Fatal("legacy OK stays non-zero for detector/pow_gate callers")
	}

	zero, err := hex.DecodeString("0061736d0100000001060160017e017f0302010007090105636865636b00000a0601040041000b")
	if err != nil {
		t.Fatal(err)
	}
	out0, err := InvokeCheckOutcome(context.Background(), zero, 1)
	if err != nil {
		t.Fatal(err)
	}
	if out0.CheckI32() != 0 || out0.OK {
		t.Fatalf("raw return 0 must stay visible: ret=%d ok=%v Ret=%d", out0.CheckI32(), out0.OK, out0.Ret)
	}
}

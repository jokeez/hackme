package sandbox

import (
	"encoding/hex"
	"testing"
)

// An element segment whose inner index count does not fit in the section must
// be rejected by the pre-parser. The count is large relative to the remaining
// bytes and small enough that the test itself does not allocate a table.
func TestRejectWasmElementInnerCountBeyondSection(t *testing.T) {
	// header, empty type unused; element section: 1 segment, flag 0,
	// i32.const 0 end, then inner count 0x80 0x02 (=256) with no indices.
	mod := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x09, 0x07, // element section, 7 bytes
		0x01,             // one segment
		0x00,             // flags / table 0
		0x41, 0x00, 0x0b, // i32.const 0; end
		0x80, 0x02, // inner count 256, no function indices follow
	}
	if err := rejectWasmHostileSections(mod); err == nil {
		t.Fatal("inner element count past the section bytes must be rejected")
	}
}

func TestRejectWasmElementInnerCountAboveCap(t *testing.T) {
	mod := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x09, 0x07,
		0x01,
		0x00,
		0x41, 0x00, 0x0b,
		0x81, 0x02, // 257 > maxWasmElemEntries (256)
	}
	if err := rejectWasmHostileSections(mod); err == nil {
		t.Fatal("inner element count above the cap must be rejected")
	}
}

func TestRejectWasmReportedElementCountShape(t *testing.T) {
	// Pre-parser only. This does not compile or instantiate the module.
	mod := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, 0x09, 0x08, 0x01, 0x01, 0x00, 0xff, 0xff, 0xff, 0xff, 0x0f}
	if err := rejectWasmHostileSections(mod); err == nil {
		t.Fatal("inflated element init count must be rejected before compile")
	}
}

func TestMinimalGateStillPassesElementParser(t *testing.T) {
	raw, err := hex.DecodeString(MinimalGateWasmHex)
	if err != nil {
		t.Fatal(err)
	}
	if err := rejectWasmHostileSections(raw); err != nil {
		t.Fatalf("minimal gate: %v", err)
	}
}

func TestWasmExportsCheckBytesReadsExportSection(t *testing.T) {
	raw, err := hex.DecodeString(MinimalGateWasmHex)
	if err != nil {
		t.Fatal(err)
	}
	if wasmModuleExportsName(raw, "check_bytes") {
		t.Fatal("minimal gate exports check, not check_bytes")
	}
	if !wasmModuleExportsName(raw, "check") {
		t.Fatal("minimal gate must export check")
	}
	// Export section only: memory named check_bytes, kind 2.
	mem := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00,
		0x07, 0x0f, 0x01, 0x0b,
		'c', 'h', 'e', 'c', 'k', '_', 'b', 'y', 't', 'e', 's',
		0x02, 0x00,
	}
	if wasmModuleExportsName(mem, "check_bytes") {
		t.Fatal("a memory export named check_bytes is not the bytes ABI")
	}
}

func TestChildOOMAfterMarkerIsNotTransient(t *testing.T) {
	if wasmValidateTransientFailure(`sandbox: wasm-validate child failed: out of memory`) {
		t.Fatal("post-marker child OOM must quarantine")
	}
	if !wasmValidateTransientFailure(`cuda: Error in initialization OutOfMemory`) {
		t.Fatal("CUDA init OOM must stay transient")
	}
}

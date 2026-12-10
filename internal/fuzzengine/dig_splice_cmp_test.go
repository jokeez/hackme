package fuzzengine

import (
	"bytes"
	"encoding/hex"
	"testing"
)

// Deep Dig havoc splices comparison tokens that were extracted once for the
// segment. These vectors are the bench corpus from before that reuse.
func TestDigHavocSpliceKeepsCachedConstants(t *testing.T) {
	resetMutPrepForTest()
	cfg := ApplyDepthTier(map[string]any{
		"mutator_dict": "null true false {} [] function return",
	}, DepthBytesCorpus)
	corpus := [][]byte{
		[]byte(`{"user":"ada","n":1}`),
		[]byte("function main() return 1 end"),
		[]byte("GET / HTTP/1.1\r\nHost: x\r\n\r\n"),
		bytesRepeat(64),
	}
	base := corpus[0]
	want := []struct {
		stage MutationStage
		salt  uint64
		hex   string
	}{
		{StageHavocBase, 1, "efbbbfc0802828287b22756497c3870b692a696f6e6597046e6f707172737475767761626364654746aef76a5b6b6cf08080af6d6e6f7071727374750c696f6e4746c2eb7472756564ad0c4781690000c07f71c1bf7273747576776162636e756c6c4445466797166a6b6cac9291904f7172292929"},
		{StageHavocBase + 7, 99, "007b7b2200752273006575724422733a00226561006472610022222cef223a6e2822223a2831617d2864286128227b2c2222f56ef322653a7231227dc2b6f8d261222c226e0000807f5c753030303070717273000000007feff8d2cd803f68696ac1bfedbfbf6b6c6d292929292929292929"},
		{StageHavocBase + 23, 0xC0FFEE, "2e7b5c22cc75ef73bb65bf72c022803a7b229061c8640261e722de2c1622726e7222653a2231007d01283b692e646100df0116033a9f7aa40b6a6b40326bc40020003a00413ff0e080e7df0182000000cd00a20000003b007f00ff00cc00ff5c5c6e5c5c725c5c74340000747275653a2e2e5ccc7d7d00ff3400fe10ffffee3a2e2e5ccc7d5c75303030307d001fcb1f00ef0000"},
		{3, 7, "00000118000001382e000000000000c1bfb9377d1717f0b2cee0f01780efbbbfc0807b5c5c6e5c5c725c5c740008734552223a00000000800001000000317d29292929"},
		{StageHavocBase + 11, 42, "787b0d220a750d73c665dd729e229b3a622222612c6422616e22222c3a22646e78220d3a0a310d7d3a22b3616461222c226e223a64780d0a0d7b2275736572223a22616461222c226e5d22616461222c226e223a64780d0a0d3a22616461222c226e223a64780d0a0d3a22616461222c22edbfbf6e7374223a64780d0a0d3a22616461222c226e223a647874696f6e780d0a0d3a22616461222c226e"},
	}
	for _, tc := range want {
		out := MutateBytesForHunt(base, tc.stage, tc.salt, 256, cfg, corpus)
		again := MutateBytesForHunt(base, tc.stage, tc.salt, 256, cfg, corpus)
		raw, err := hex.DecodeString(tc.hex)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out, raw) || !bytes.Equal(again, raw) {
			t.Fatalf("stage %d salt %d bytes changed\n got %x\nwant %x", tc.stage, tc.salt, out, raw)
		}
	}

	// A token that is not in the corpus must be the one inserted. Re-extracting
	// the corpus inside the splice would not produce it.
	got := spliceCmpConst([]byte("hello"), [][]byte{[]byte("ZZ")}, 0, 64)
	if !bytes.Equal(got, []byte("ZZhello")) {
		t.Fatalf("splice used %q, want provided constant ZZ", got)
	}
}

package fuzzengine

import "testing"

func BenchmarkDigBytesDeepHavoc(b *testing.B) {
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
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = MutateBytesForHunt(base, StageHavocBase+MutationStage(i%24), uint64(i+1), 256, cfg, corpus)
	}
}

func bytesRepeat(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte('a' + i%23)
	}
	return out
}

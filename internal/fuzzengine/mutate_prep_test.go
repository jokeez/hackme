package fuzzengine

import (
	"bytes"
	"testing"
)

// Two corpora that occupy one backing array must not share comparison tokens.
// The cache used to key on the pointer and the length, so a freed or reused
// buffer of the same size took a hit and the coordinator replayed different bytes.
func TestHuntMutMaterialsDoesNotReuseAddress(t *testing.T) {
	resetMutPrepForTest()
	cfg := map[string]any{"mutator_dict": "alpha beta"}
	buf := bytes.Repeat([]byte{0x11}, 16)
	first := [][]byte{buf}
	_, cmpA := huntMutMaterials(cfg, first)
	if len(cmpA) == 0 {
		t.Fatal("first corpus produced no comparison tokens")
	}
	copy(buf, bytes.Repeat([]byte{0x22}, 16))
	second := [][]byte{buf}
	_, cmpB := huntMutMaterials(cfg, second)
	if tokensEqual(cmpA, cmpB) {
		t.Fatal("reused address returned the first corpus tokens")
	}
	_, again := huntMutMaterials(cfg, [][]byte{append([]byte(nil), buf...)})
	if !tokensEqual(cmpB, again) {
		t.Fatal("same bytes missed the content cache")
	}
}

func TestParseDictTokensDoesNotReuseAddress(t *testing.T) {
	resetMutPrepForTest()
	buf := []byte(`"aaaa" "bbbb"`)
	first := ParseDictTokens(buf)
	if !tokensEqual(first, [][]byte{[]byte("aaaa"), []byte("bbbb")}) {
		t.Fatalf("first dict %#v", first)
	}
	copy(buf, []byte(`"cccc" "dddd"`))
	second := ParseDictTokens(buf)
	if tokensEqual(first, second) {
		t.Fatal("reused dict buffer returned the first tokens")
	}
	if !tokensEqual(second, [][]byte{[]byte("cccc"), []byte("dddd")}) {
		t.Fatalf("second dict %#v", second)
	}
}

func tokensEqual(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

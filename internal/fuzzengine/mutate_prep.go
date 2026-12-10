package fuzzengine

import (
	"crypto/sha256"
	"encoding/binary"
	"sync"
)

// Dictionary tokens and corpus comparison constants do not depend on the
// stage or the salt. A Dig segment calls the mutator once per exec, so
// reparsing them every time dominated the byte path after deep havoc.
//
// The cache key is a hash of the bytes. A pointer plus a length is not
// enough: after those slices are freed, a later corpus or dict of the same
// size can be allocated at the same addresses with different contents and
// would otherwise take a hit. The worker and the coordinator each run this
// path, so a stale hit would make replay store bytes the worker did not run.

var (
	dictTokMu  sync.Mutex
	dictTokKey [32]byte
	dictTokSet bool
	dictTok    [][]byte

	mutPrepMu        sync.Mutex
	mutPrepValid     bool
	mutPrepDictKey   [32]byte
	mutPrepCorpusKey [32]byte
	mutPrepDict      []byte
	mutPrepCmp       [][]byte
)

func resetMutPrepForTest() {
	dictTokMu.Lock()
	dictTokKey = [32]byte{}
	dictTokSet = false
	dictTok = nil
	dictTokMu.Unlock()
	mutPrepMu.Lock()
	mutPrepValid = false
	mutPrepDictKey = [32]byte{}
	mutPrepCorpusKey = [32]byte{}
	mutPrepDict, mutPrepCmp = nil, nil
	mutPrepMu.Unlock()
}

// mutDictBytes is the dictionary text this config will parse. A non-string
// value is not cached: two campaigns must not share a key we cannot hash.
func mutDictBytes(cfg map[string]any) (raw []byte, cacheable bool) {
	if cfg == nil {
		return nil, true
	}
	v, ok := cfg["mutator_dict"]
	if !ok || v == nil {
		return nil, true
	}
	switch d := v.(type) {
	case string:
		return []byte(d), true
	case []byte:
		return append([]byte(nil), d...), true
	default:
		return nil, false
	}
}

// contentKey hashes length-prefixed parts. Equal pointers with different
// bytes do not match, and a freed backing array cannot collide by address.
func contentKey(parts ...[]byte) [32]byte {
	h := sha256.New()
	var n [8]byte
	binary.LittleEndian.PutUint64(n[:], uint64(len(parts)))
	_, _ = h.Write(n[:])
	for _, p := range parts {
		binary.LittleEndian.PutUint64(n[:], uint64(len(p)))
		_, _ = h.Write(n[:])
		_, _ = h.Write(p)
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

// huntMutMaterials returns the merged dictionary and comparison constants for
// this config and corpus. A repeated call with the same dict bytes and the
// same corpus bytes reuses the previous result.
func huntMutMaterials(cfg map[string]any, corpus [][]byte) (dict []byte, cmp [][]byte) {
	rawDict, cacheable := mutDictBytes(cfg)
	dictKey := contentKey(rawDict)
	corpusKey := contentKey(corpus...)
	if cacheable {
		mutPrepMu.Lock()
		if mutPrepValid && mutPrepDictKey == dictKey && mutPrepCorpusKey == corpusKey {
			dict, cmp = mutPrepDict, mutPrepCmp
			mutPrepMu.Unlock()
			return dict, cmp
		}
		mutPrepMu.Unlock()
	}
	dict = EffectiveMutatorDict(cfg, corpus)
	if len(corpus) > 0 {
		cmp = ExtractCmpConstants(corpus...)
	}
	if cacheable {
		stored := append([]byte(nil), dict...)
		mutPrepMu.Lock()
		mutPrepValid = true
		mutPrepDictKey, mutPrepCorpusKey = dictKey, corpusKey
		mutPrepDict = stored
		mutPrepCmp = cmp
		mutPrepMu.Unlock()
		dict = stored
	}
	return dict, cmp
}

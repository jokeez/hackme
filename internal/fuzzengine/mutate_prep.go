package fuzzengine

import (
	"sync"
	"unsafe"
)

// Dictionary tokens and corpus comparison constants do not depend on the
// stage or the salt. A Dig segment calls the mutator once per exec, so
// reparsing them every time dominated the byte path after deep havoc.

var (
	dictTokMu  sync.Mutex
	dictTokPtr uintptr
	dictTokN   int
	dictTok    [][]byte

	mutPrepMu    sync.Mutex
	mutPrepValid bool
	mutPrepDPtr  uintptr
	mutPrepDN    int
	mutPrepStamp []corpusItem
	mutPrepDict  []byte
	mutPrepCmp   [][]byte
)

type corpusItem struct {
	p uintptr
	n int
}

func resetMutPrepForTest() {
	dictTokMu.Lock()
	dictTokPtr, dictTokN, dictTok = 0, 0, nil
	dictTokMu.Unlock()
	mutPrepMu.Lock()
	mutPrepValid = false
	mutPrepDPtr, mutPrepDN = 0, 0
	mutPrepStamp = nil
	mutPrepDict, mutPrepCmp = nil, nil
	mutPrepMu.Unlock()
}

func mutDictIdentity(cfg map[string]any) (uintptr, int, bool) {
	if cfg == nil {
		return 0, 0, true
	}
	raw, ok := cfg["mutator_dict"]
	if !ok || raw == nil {
		return 1, 0, true
	}
	switch v := raw.(type) {
	case string:
		if v == "" {
			return 1, 0, true
		}
		return uintptr(unsafe.Pointer(unsafe.StringData(v))), len(v), true
	case []byte:
		if len(v) == 0 {
			return 2, 0, true
		}
		return uintptr(unsafe.Pointer(unsafe.SliceData(v))), len(v), true
	default:
		return 0, 0, false
	}
}

func corpusStamp(corpus [][]byte) []corpusItem {
	out := make([]corpusItem, len(corpus))
	for i := range corpus {
		out[i].n = len(corpus[i])
		if len(corpus[i]) > 0 {
			out[i].p = uintptr(unsafe.Pointer(unsafe.SliceData(corpus[i])))
		}
	}
	return out
}

func stampEqual(a, b []corpusItem) bool {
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

// huntMutMaterials returns the merged dictionary and comparison constants for
// this config and corpus. A repeated call with the same dict backing and the
// same input bytes reuses the previous result. The bytes of a cached input
// must not be edited in place.
func huntMutMaterials(cfg map[string]any, corpus [][]byte) (dict []byte, cmp [][]byte) {
	dptr, dn, cacheable := mutDictIdentity(cfg)
	stamp := corpusStamp(corpus)
	if cacheable {
		mutPrepMu.Lock()
		if mutPrepValid && mutPrepDPtr == dptr && mutPrepDN == dn && stampEqual(mutPrepStamp, stamp) {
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
		mutPrepMu.Lock()
		mutPrepValid = true
		mutPrepDPtr, mutPrepDN = dptr, dn
		mutPrepStamp = append(mutPrepStamp[:0], stamp...)
		mutPrepDict, mutPrepCmp = dict, cmp
		mutPrepMu.Unlock()
	}
	return dict, cmp
}

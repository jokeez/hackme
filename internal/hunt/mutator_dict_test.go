package hunt

import (
	"strings"
	"testing"
)

func TestMutatorDictForTargetJSON(t *testing.T) {
	d := MutatorDictForTarget("cjson")
	if len(d) == 0 || d[0] != '{' {
		t.Fatalf("dict=%q", d)
	}
	if !bytesContains(d, []byte("NaN")) {
		t.Fatalf("expected NaN token in expanded JSON dict: %q", d)
	}
}

func TestMutatorDictForTargetXML(t *testing.T) {
	d := MutatorDictForTarget("expat")
	if len(d) == 0 || d[0] != '<' {
		t.Fatalf("dict=%q", d)
	}
	if !bytesContains(d, []byte("&quot;")) {
		t.Fatalf("expected &quot; in expanded XML dict: %q", d)
	}
}

func TestMutatorDictForTargetMsgpack(t *testing.T) {
	d := MutatorDictForTarget("lib_msgpack_codec")
	if len(d) == 0 || d[0] != 0x80 {
		t.Fatalf("dict=%v", d)
	}
	if !bytesContains(d, []byte{0xc0}) {
		t.Fatalf("expected msgpack nil (0xc0) in expanded dict: %v", d)
	}
}

func TestMutatorDictGenericFallback(t *testing.T) {
	d := MutatorDictForTarget("libpng")
	if len(d) == 0 {
		t.Fatal("unknown catalog target should still get a generic dict")
	}
	text := LibFuzzerDictTextForTarget("libpng")
	if !strings.Contains(text, "\"%n\"") || !strings.Contains(text, "\"2147483648\"") {
		t.Fatalf("generic lf dict=%q", text)
	}
}

func TestLibFuzzerDictTextProfiles(t *testing.T) {
	js := LibFuzzerDictTextForTarget("jsmn")
	if !strings.Contains(js, "\"null\"") || !strings.Contains(js, "\"NaN\"") {
		t.Fatalf("json dict=%q", js)
	}
	msg := LibFuzzerDictTextForTarget("lib_msgpack_codec")
	if !strings.Contains(msg, `\x80`) || !strings.Contains(msg, `\xc0`) {
		t.Fatalf("msgpack dict=%q", msg)
	}
	if LibFuzzerDictTextForTarget("") != "" {
		t.Fatal("empty target must not invent a dict")
	}
}

func TestEnsureLibFuzzerDictKeepsPackDict(t *testing.T) {
	cfg := map[string]any{"libfuzzer_dict": "hw_magic=\"HWIR\"\n"}
	EnsureLibFuzzerDict(cfg, "jsmn")
	if cfg["libfuzzer_dict"] != "hw_magic=\"HWIR\"\n" {
		t.Fatalf("pack dict overwritten: %#v", cfg["libfuzzer_dict"])
	}
	empty := map[string]any{}
	EnsureLibFuzzerDict(empty, "cjson")
	s, _ := empty["libfuzzer_dict"].(string)
	if !strings.Contains(s, "\"null\"") {
		t.Fatalf("catalog dict=%q", s)
	}
}

func TestApplyHuntMutatorDict(t *testing.T) {
	cfg := map[string]any{}
	ApplyHuntMutatorDict(cfg, "jsmn")
	if cfg["mutator_dict"] == nil {
		t.Fatal("expected mutator_dict")
	}
	if cfg["hunt_mutator_profile"] != "json" {
		t.Fatalf("profile=%v", cfg["hunt_mutator_profile"])
	}
}

func bytesContains(haystack, needle []byte) bool {
	if len(needle) == 0 {
		return true
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		ok := true
		for j := 0; j < len(needle); j++ {
			if haystack[i+j] != needle[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// Every catalog target maps to the dictionary profile its format needs. This pins the
// mis-mappings that were fixed: cfgpack/mpack/cmp are MessagePack and libcbor/tinycbor
// are CBOR (both were in the JSON set), cmark is Markdown (was XML), cyaml is YAML (was
// TOML); and the formats that used to fall to generic now have their own profile.
func TestHuntProfileMappings(t *testing.T) {
	want := map[string]string{
		// fixed mis-mappings
		"cfgpack": "msgpack", "mpack": "msgpack", "cmp": "msgpack",
		"libcbor": "cbor", "tinycbor": "cbor",
		"cmark": "markdown", "cyaml": "yaml",
		// formats that used to be generic
		"wren": "script", "lua": "script", "quickjs": "script", "duktape": "script",
		"libyaml": "yaml", "gpslib": "nmea", "hiredis": "resp", "redisx": "resp",
		"pcre2": "regex", "oniguruma": "regex", "md4c": "markdown",
		"picohttpparser": "http", "nghttp2": "http", "uriparser": "uri",
		// unchanged, still correct
		"jsmn": "json", "cjson": "json", "expat": "xml", "libxml2": "xml",
		"quick_xml": "xml", "inih": "ini", "libucl": "ini", "tomlc99": "toml", "tomlc17": "toml",
	}
	for id, prof := range want {
		if got := huntProfileForTarget(id); got != prof {
			t.Errorf("%s: profile %q, want %q", id, got, prof)
		}
		// Both outputs must be non-empty for a known target.
		if len(MutatorDictForTarget(id)) == 0 {
			t.Errorf("%s: empty mutator dict", id)
		}
		if LibFuzzerDictTextForTarget(id) == "" {
			t.Errorf("%s: empty libfuzzer dict", id)
		}
	}
	// A JSON parser must never be handed CBOR/msgpack bytes and vice-versa.
	if bytesContains(MutatorDictForTarget("tinycbor"), []byte("null")) {
		t.Error("cbor target got a JSON token")
	}
	if MutatorDictForTarget("cjson")[0] != '{' {
		t.Error("json target lost its JSON dict")
	}
}

// Every profile's -dict body must be well-formed: a quoted token per line, no bare
// unquoted bytes, nothing over 64 chars — libFuzzer aborts the whole dictionary on a
// single malformed line.
func TestLibFuzzerDictWellFormed(t *testing.T) {
	for _, id := range []string{
		"wren", "libyaml", "gpslib", "hiredis", "pcre2", "md4c", "picohttpparser",
		"uriparser", "tinycbor", "cfgpack", "jsmn", "expat",
	} {
		text := LibFuzzerDictTextForTarget(id)
		for _, line := range strings.Split(text, "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if !strings.HasPrefix(line, `"`) || !strings.HasSuffix(line, `"`) {
				t.Errorf("%s: unquoted dict line %q (libFuzzer would reject the file)", id, line)
			}
			if len(line) > 66 { // 64 + two quotes
				t.Errorf("%s: dict line over length: %q", id, line)
			}
		}
	}
}

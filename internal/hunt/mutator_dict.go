package hunt

import "strings"

// Per-profile splice dictionaries (flat byte blobs for the mutator) and token sets
// (quoted -dict= lines for libFuzzer). A target maps to exactly one profile; both the
// coordinator's config stamping and the worker's fallback read the same mapping.
var (
	huntDictJSON     = []byte("{}[]\":,nulltruefalseNaNInfinitynumber\\x00\\xff\\u0000\\u")
	huntDictXML      = []byte(`<>&lt;&gt;&amp;&quot;&apos;CDATA<?xml"'=/><!--`)
	huntDictINI      = []byte("#=\n\r\t[section]key=value;truefalseyesno")
	huntDictTOML     = []byte("#=\n[]key=value\"\"''truefalse1970-01-01T00:00:00Z")
	huntDictMsg      = []byte("\x80\x81\x82\x83\x84\x85\x86\x87\x88\x89\x90\x91\xa0\xa1\xdc\xdd\xde\xdf\xc0\xc2\xc3")
	huntDictCBOR     = []byte("\x80\x81\x82\x9f\xa0\xa1\xbf\x18\x19\x1a\x20\x40\x60\xf4\xf5\xf6\xf7\xfa\xfb\xff")
	huntDictScript   = []byte("varfunctionclassreturnifelseforwhileprintnewtruefalsenull{}()[].,\"")
	huntDictYAML     = []byte("key:- ---|>truefalsenull~[]{}#&*? ")
	huntDictNMEA     = []byte("$GPGGA,GPRMC,GPGSV,GPGLL,*NEWS.")
	huntDictResp     = []byte("+OK\r\n$*:-ERR1234567890")
	huntDictRegex    = []byte("()[]{}|*+?.^$\\d\\w\\s\\b\\D-,")
	huntDictMarkdown = []byte("#*_`\n>-[]()!|~ ")
	huntDictHTTP     = []byte("GET POST HTTP/1.1\r\nHost: Content-Length: \r\n\r\n")
	huntDictURI      = []byte("https://http://://?#&=/@:..mailto:")
	huntDictGeneric  = []byte("truefalseNaNnull%n%s../2147483648-1\x00\xff")
)

// huntProfileForTarget resolves a catalog/inventory id to one dictionary profile. The
// maps are explicit so a binary format is never handed a JSON dictionary: that was the
// bug this replaced, where cfgpack/libcbor/tinycbor sat in the JSON set, cmark in XML,
// and cyaml in TOML.
func huntProfileForTarget(targetID string) string {
	id := strings.TrimSpace(strings.ToLower(targetID))
	if id == "" {
		return "generic"
	}
	if p, ok := huntProfileByTarget[id]; ok {
		return p
	}
	// Inventory parser-class ids and anything that looks like JSON lean JSON; a literal
	// "msgpack" in the id is MessagePack. These are the only fuzzy fallbacks.
	switch {
	case strings.Contains(id, "msgpack"):
		return "msgpack"
	case strings.HasPrefix(id, "inv_"), strings.Contains(id, "json"), strings.Contains(id, "parse"):
		return "json"
	default:
		return "generic"
	}
}

// huntProfileByTarget is the one source of truth for target -> profile.
var huntProfileByTarget = func() map[string]string {
	sets := map[string][]string{
		"json":     {"jsmn", "cjson", "parson", "yyjson", "jansson", "centijson", "cj5", "mjson", "sheredom", "frozen", "jsonparser", "json-c", "spl", "diffstorm", "csonh", "jes", "sjh", "xchange"},
		"xml":      {"expat", "mxml", "libxml2", "quick_xml"},
		"ini":      {"inih", "libconfini", "libucl"},
		"toml":     {"tomlc99", "tomlc17"},
		"yaml":     {"libyaml", "cyaml"},
		"msgpack":  {"mpack", "cmp", "cfgpack"},
		"cbor":     {"libcbor", "tinycbor"},
		"script":   {"wren", "lua", "quickjs", "duktape"},
		"nmea":     {"gpslib"},
		"resp":     {"hiredis", "redisx"},
		"regex":    {"pcre2", "oniguruma"},
		"markdown": {"md4c", "cmark"},
		"http":     {"picohttpparser", "nghttp2"},
		"uri":      {"uriparser"},
	}
	m := make(map[string]string)
	for profile, ids := range sets {
		for _, id := range ids {
			m[id] = profile
		}
	}
	return m
}()

var huntByteDictByProfile = map[string][]byte{
	"json": huntDictJSON, "xml": huntDictXML, "ini": huntDictINI, "toml": huntDictTOML,
	"yaml": huntDictYAML, "msgpack": huntDictMsg, "cbor": huntDictCBOR, "script": huntDictScript,
	"nmea": huntDictNMEA, "resp": huntDictResp, "regex": huntDictRegex, "markdown": huntDictMarkdown,
	"http": huntDictHTTP, "uri": huntDictURI, "generic": huntDictGeneric,
}

// MutatorDictForTarget returns domain splice dictionary bytes for a catalog target.
func MutatorDictForTarget(targetID string) []byte {
	if strings.TrimSpace(targetID) == "" {
		return nil
	}
	d, ok := huntByteDictByProfile[huntProfileForTarget(targetID)]
	if !ok {
		d = huntDictGeneric
	}
	return append([]byte(nil), d...)
}

// ApplyHuntMutatorDict sets mutator_dict when not already present.
func ApplyHuntMutatorDict(cfg map[string]any, targetID string) {
	if cfg == nil {
		return
	}
	if _, ok := cfg["mutator_dict"]; ok {
		return
	}
	if d := MutatorDictForTarget(targetID); len(d) > 0 {
		cfg["mutator_dict"] = d
		cfg["hunt_mutator_profile"] = mutatorProfileForTarget(targetID)
	}
}

func mutatorProfileForTarget(targetID string) string {
	return huntProfileForTarget(targetID)
}

// Profile libFuzzer dictionaries (quoted tokens / \x lines). Byte mutator_dict
// stays the flat splice blob; -dict= needs this grammar or libFuzzer rejects it.
var (
	lfTokensJSON     = []string{"null", "true", "false", "NaN", "Infinity", "{}", "[]", "key", "0", "1e309", "\"", "\\u0000"}
	lfTokensXML      = []string{"<?xml", "CDATA", "<![CDATA[", "]]>", "&lt;", "&gt;", "&amp;", "&quot;", "<!--", "-->"}
	lfTokensINI      = []string{"[section]", "key=value", "true", "false", "yes", "no"}
	lfTokensTOML     = []string{"[table]", "key=value", "true", "false", "1970-01-01T00:00:00Z"}
	lfTokensYAML     = []string{"key:", "- ", "---", "|", ">", "true", "false", "null", "~", "[]", "{}", "? "}
	lfTokensMsg      = []string{`\x80`, `\xc0`, `\xa0`, `\xdc\x00\x01`, `\xdd\x00\x00\x00\x01`, `\xde`}
	lfTokensCBOR     = []string{`\x80`, `\x9f`, `\xa0`, `\xbf`, `\x18`, `\x1a`, `\xf5`, `\xf6`, `\xff`}
	lfTokensScript   = []string{"var ", "function", "class ", "return ", "if ", "else ", "for ", "while ", "print", "true", "false", "null", "{", "}", "(", ")"}
	lfTokensNMEA     = []string{"$GPGGA", "$GPRMC", "$GPGSV", "$GPGLL", ",", "*", "N", "E", "W", "S"}
	lfTokensResp     = []string{"+OK", "$3", "*2", ":1", "-ERR", "$-1", "*-1", `\x0d\x0a`}
	lfTokensRegex    = []string{"(", ")", "[", "]", "{2,3}", "|", "*", "+", "?", ".", "^", "$", `\d`, `\w`, "(?<n>", "a-z"}
	lfTokensMarkdown = []string{"# ", "## ", "* ", "- ", "> ", "`", "```", "[", "](", "![", "|", "_", "~~"}
	lfTokensHTTP     = []string{"GET ", "POST ", "HTTP/1.1", "Host: ", "Content-Length: ", `\x0d\x0a`, `\x0d\x0a\x0d\x0a`}
	lfTokensURI      = []string{"https://", "http://", "://", "?", "#", "&", "=", "/", "@", ":", "../", "mailto:"}
	lfTokensGen      = []string{"%n", "%s", "../", "2147483648", "-1", "4294967295", "NaN", "null", `\x00`, `\xff`, "A"}
)

var lfTokensByProfile = map[string][]string{
	"json": lfTokensJSON, "xml": lfTokensXML, "ini": lfTokensINI, "toml": lfTokensTOML,
	"yaml": lfTokensYAML, "msgpack": lfTokensMsg, "cbor": lfTokensCBOR, "script": lfTokensScript,
	"nmea": lfTokensNMEA, "resp": lfTokensResp, "regex": lfTokensRegex, "markdown": lfTokensMarkdown,
	"http": lfTokensHTTP, "uri": lfTokensURI, "generic": lfTokensGen,
}

// LibFuzzerDictTextForTarget is a -dict= file body for catalog and inventory ids.
// Unknown targets still get a generic boundary dict so the fleet is not dict-less.
func LibFuzzerDictTextForTarget(targetID string) string {
	if strings.TrimSpace(targetID) == "" {
		return ""
	}
	toks, ok := lfTokensByProfile[huntProfileForTarget(targetID)]
	if !ok {
		toks = lfTokensGen
	}
	return formatLibFuzzerDict(toks)
}

// EnsureLibFuzzerDict stamps libfuzzer_dict when the campaign has none.
// Inventory pack *.dict (already applied) is left untouched.
func EnsureLibFuzzerDict(cfg map[string]any, targetID string) {
	if cfg == nil {
		return
	}
	if len(LibFuzzerDictFromConfig(cfg)) > 0 {
		return
	}
	if text := LibFuzzerDictTextForTarget(targetID); text != "" {
		cfg["libfuzzer_dict"] = text
	}
}

func formatLibFuzzerDict(tokens []string) string {
	var b strings.Builder
	b.WriteString("# hackme hunt profile dict\n")
	seen := map[string]struct{}{}
	for _, t := range tokens {
		t = strings.TrimSpace(t)
		if t == "" || strings.ContainsAny(t, "\n\r") || len(t) > 64 {
			continue
		}
		if _, ok := seen[t]; ok {
			continue
		}
		seen[t] = struct{}{}
		if strings.HasPrefix(t, `\x`) {
			// libFuzzer's ParseDictionaryFile only accepts a quoted value: a bare
			// \x00 line aborts the whole dictionary and the session exits before it
			// runs ("ParseDictionaryFile: error in line N", cov 0, 0 execs). Hex
			// escapes are interpreted inside the quotes, so quote without escaping
			// the backslash.
			b.WriteByte('"')
			b.WriteString(t)
			b.WriteByte('"')
			b.WriteByte('\n')
			continue
		}
		esc := strings.ReplaceAll(t, `\`, `\\`)
		esc = strings.ReplaceAll(esc, `"`, `\"`)
		b.WriteByte('"')
		b.WriteString(esc)
		b.WriteByte('"')
		b.WriteByte('\n')
	}
	return b.String()
}

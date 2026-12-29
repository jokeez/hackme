package hunt

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

const (
	synthShapeBytesSize     = "bytes_size"
	synthShapeBytesSizeCStr = "bytes_size_cstr"
	synthHarnessName        = "hackme_synth_harness.c"
	synthMaxHeaderBytes     = 1 << 20
)

var reSynthSymbol = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// SynthRequested reports a constrained harness-synthesis request.
func SynthRequested(req CreateRequest) bool {
	return strings.TrimSpace(req.SynthInclude) != "" || strings.TrimSpace(req.SynthSymbol) != "" || strings.TrimSpace(req.SynthShape) != ""
}

// ValidateSynthSpec fail-closes unless the customer named a header, a C symbol,
// and a call shape. Prose target_desc is not a synthesizer.
func ValidateSynthSpec(include, symbol, shape string) (string, string, string, error) {
	include = strings.TrimSpace(include)
	symbol = strings.TrimSpace(symbol)
	shape = strings.TrimSpace(strings.ToLower(shape))
	if include == "" || symbol == "" || shape == "" {
		return "", "", "", fmt.Errorf("hunt synth: synth_include, synth_symbol, and synth_shape are required together")
	}
	if strings.ContainsRune(include, 0) || strings.ContainsAny(include, "\"\\\n\r") {
		return "", "", "", fmt.Errorf("hunt synth: synth_include rejected")
	}
	if strings.HasPrefix(include, "/") || strings.HasPrefix(include, `\`) || (len(include) >= 2 && include[1] == ':') {
		return "", "", "", fmt.Errorf("hunt synth: synth_include must be relative to the pinned tree")
	}
	if strings.Contains(include, "..") {
		return "", "", "", fmt.Errorf("hunt synth: synth_include path traversal rejected")
	}
	for _, r := range include {
		if r == '\\' || unicode.IsControl(r) {
			return "", "", "", fmt.Errorf("hunt synth: synth_include rejected")
		}
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '/' || r == '-' {
			continue
		}
		return "", "", "", fmt.Errorf("hunt synth: synth_include rejected")
	}
	ext := strings.ToLower(filepath.Ext(include))
	if ext != ".h" && ext != ".hpp" && ext != ".hh" {
		return "", "", "", fmt.Errorf("hunt synth: synth_include must be a header")
	}
	if !reSynthSymbol.MatchString(symbol) {
		return "", "", "", fmt.Errorf("hunt synth: synth_symbol rejected")
	}
	if symbol == "LLVMFuzzerTestOneInput" || symbol == "LLVMFuzzerInitialize" || symbol == "main" {
		return "", "", "", fmt.Errorf("hunt synth: synth_symbol rejected")
	}
	switch shape {
	case synthShapeBytesSize, synthShapeBytesSizeCStr:
	default:
		return "", "", "", fmt.Errorf("hunt synth: synth_shape must be bytes_size or bytes_size_cstr")
	}
	return include, symbol, shape, nil
}

// WriteSynthHarness writes one C harness beside the named header in a pin
// snapshot. The file exports LLVMFuzzerTestOneInput and calls the symbol.
// Compile and link still fail closed if the symbol or shape does not match.
func WriteSynthHarness(pinPath, include, symbol, shape string) (string, error) {
	include, symbol, shape, err := ValidateSynthSpec(include, symbol, shape)
	if err != nil {
		return "", err
	}
	pinPath = strings.TrimSpace(pinPath)
	if pinPath == "" {
		return "", fmt.Errorf("hunt synth: pin required")
	}
	headerAbs, err := SafeJoinUnder(pinPath, include)
	if err != nil {
		return "", fmt.Errorf("hunt synth: synth_include rejected")
	}
	st, err := SafeStatUnder(pinPath, headerAbs)
	if err != nil || !st.Mode().IsRegular() {
		return "", fmt.Errorf("hunt synth: header not found in the pinned commit")
	}
	if st.Size() <= 0 || st.Size() > synthMaxHeaderBytes {
		return "", fmt.Errorf("hunt synth: header size rejected")
	}
	if _, err := SafeReadFileUnder(pinPath, headerAbs); err != nil {
		return "", fmt.Errorf("hunt synth: header not readable")
	}
	dirRel := filepath.Dir(include)
	sourceRel := synthHarnessName
	if dirRel != "." && dirRel != "" {
		sourceRel = filepath.ToSlash(filepath.Join(dirRel, synthHarnessName))
	}
	dest, err := SafeJoinUnder(pinPath, sourceRel)
	if err != nil {
		return "", fmt.Errorf("hunt synth: harness path rejected")
	}
	if existing, serr := os.Lstat(dest); serr == nil {
		if !existing.Mode().IsRegular() {
			return "", fmt.Errorf("hunt synth: %s is not a regular file", sourceRel)
		}
		prev, rerr := SafeReadFileUnder(pinPath, dest)
		if rerr != nil || !strings.Contains(string(prev), "Hunt synth harness") {
			return "", fmt.Errorf("hunt synth: %s already exists in the pinned tree", sourceRel)
		}
	}
	if synthIncludeLiteral(include) != filepath.ToSlash(include) {
		return "", fmt.Errorf("hunt synth: synth_include rejected")
	}
	body := synthHarnessSource(include, symbol, shape)
	if err := fsMkdirAllParent(dest, 0o755); err != nil {
		return "", err
	}
	// writeFileBeneath refuses symlink components. os.WriteFile would follow a
	// planted link and overwrite a file outside the pin snapshot.
	if err := writeFileBeneath(pinPath, dest, []byte(body), 0o644); err != nil {
		return "", fmt.Errorf("hunt synth: harness write rejected")
	}
	return sourceRel, nil
}

func synthIncludeLiteral(include string) string {
	include = filepath.ToSlash(include)
	var b strings.Builder
	for _, r := range include {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == '/' || r == '-' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func synthHarnessSource(include, symbol, shape string) string {
	// strconv.Quote emits a complete C string literal, so a header path cannot
	// close the #include quotes even if a later caller skipped validation.
	quotedInclude := strconv.Quote(synthIncludeLiteral(include))
	var call string
	switch shape {
	case synthShapeBytesSizeCStr:
		call = fmt.Sprintf(`	char *text = (char *)malloc(size + 1);
	if (!text) {
		return 0;
	}
	memcpy(text, data, size);
	text[size] = 0;
	(void)%s(text, size);
	free(text);`, symbol)
	default:
		call = fmt.Sprintf(`	(void)%s(data, size);`, symbol)
	}
	return fmt.Sprintf(`/* Hunt synth harness — generated LLVMFuzzerTestOneInput */
#include %s
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

int LLVMFuzzerTestOneInput(const uint8_t *data, size_t size) {
%s
	return 0;
}
`, quotedInclude, call)
}

// PrepareHireSource resolves source_rel or writes a synth harness into the pin.
func PrepareHireSource(pinPath string, req CreateRequest) (string, error) {
	if SynthRequested(req) {
		if strings.TrimSpace(req.SourceRel) != "" {
			return "", fmt.Errorf("hunt synth: send source_rel or synth fields, not both")
		}
		return WriteSynthHarness(pinPath, req.SynthInclude, req.SynthSymbol, req.SynthShape)
	}
	return ValidateHireSourceRel(req.SourceRel)
}

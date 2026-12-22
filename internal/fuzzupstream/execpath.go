package fuzzupstream

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Absolute harness path allowlist — FindString return is a CodeQL command/path barrier.
// Unicode profile paths are allowed. The match still rejects separators inside a segment.
var reAbsBinPath = regexp.MustCompile(`^(/[\p{L}\p{N} ._+-]+)+$`)
var reAbsBinPathWin = regexp.MustCompile(`(?i)^[A-Z]:(/[\p{L}\p{N} ._+-]+)+$`)

func absBinPathAllowed(abs string) bool {
	if reAbsBinPath.MatchString(abs) {
		return true
	}
	return reAbsBinPathWin.MatchString(filepath.ToSlash(abs))
}

// ValidateBinPath ensures an ASAN harness binary path is a cleaned absolute regular file
// with no path escape / shell metacharacters (CodeQL command-injection barrier).
func ValidateBinPath(binPath string) (string, error) {
	binPath = strings.TrimSpace(binPath)
	if binPath == "" {
		return "", errors.New("fuzzupstream: empty binary path")
	}
	if strings.ContainsAny(binPath, "\t\n\r;|&$`\\\"'") {
		return "", errors.New("fuzzupstream: binary path contains forbidden characters")
	}
	if !filepath.IsAbs(binPath) {
		return "", errors.New("fuzzupstream: binary path must be absolute")
	}
	abs, err := filepath.Abs(filepath.Clean(binPath))
	if err != nil {
		return "", err
	}
	if strings.Contains(abs, string(filepath.Separator)+".."+string(filepath.Separator)) || strings.HasSuffix(abs, string(filepath.Separator)+"..") {
		return "", errors.New("fuzzupstream: binary path escapes")
	}
	if !absBinPathAllowed(abs) {
		return "", fmt.Errorf("fuzzupstream: binary path rejected by allowlist")
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("fuzzupstream: binary: %w", err)
	}
	if !st.Mode().IsRegular() {
		return "", errors.New("fuzzupstream: binary must be a regular file")
	}
	return abs, nil
}

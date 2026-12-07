package fuzzingcli

import (
	"os"
	"path/filepath"
)

func mkdirAllFor(absFile string) error            { return os.MkdirAll(filepath.Dir(absFile), 0o755) }
func writeFileFor(absFile string, b []byte) error { return os.WriteFile(absFile, b, 0o644) }

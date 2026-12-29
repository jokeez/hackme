package hunt

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Local FindString allowlists (same file as path sinks) for CodeQL path-injection.
var (
	reHireOwnerHash = regexp.MustCompile(`^[a-f0-9]{8,128}$`)
	reHireOwnerPath = regexp.MustCompile(`^(/[\p{L}\p{N} ._+-]+)+$`)
)

func hireOwnerFile(repoRoot, hash string) (string, error) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	safeHash := reHireOwnerHash.FindString(hash)
	if safeHash == "" || safeHash != hash || !ValidHarnessHash(safeHash) {
		return "", fmt.Errorf("hunt hire: invalid harness_hash")
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	joined, err := SafeJoinUnder(repoRoot, ".cache", "hunt-hire-owners", safeHash)
	if err != nil {
		return "", err
	}
	safePath := reHireOwnerPath.FindString(joined)
	if safePath == "" || safePath != joined {
		return "", fmt.Errorf("hunt hire: owner bind path rejected")
	}
	return safePath, nil
}

func hireOwnerSinkPath(path string) (string, error) {
	path = filepath.Clean(strings.TrimSpace(path))
	safePath := reHireOwnerPath.FindString(path)
	if safePath == "" || safePath != path {
		return "", fmt.Errorf("hunt hire: owner bind path rejected")
	}
	return safePath, nil
}

// BindHireHarnessOwner records the payer that published or built a hire harness.
func BindHireHarnessOwner(repoRoot, hash, owner string) error {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return fmt.Errorf("hunt hire: owner required to bind harness")
	}
	path, err := hireOwnerFile(repoRoot, hash)
	if err != nil {
		return err
	}
	path, err = hireOwnerSinkPath(path)
	if err != nil {
		return err
	}
	if raw, rerr := os.ReadFile(path); rerr == nil {
		got := strings.TrimSpace(string(raw))
		if got != "" && got != owner {
			return fmt.Errorf("hunt hire: harness_hash is bound to another owner")
		}
		if got == owner {
			return nil
		}
	}
	dir, err := hireOwnerSinkPath(filepath.Dir(path))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return SafeWriteFileUnder(repoRoot, path, []byte(owner+"\n"), 0o600)
}

// CheckHireHarnessOwner requires the attaching campaign owner to match the bind.
func CheckHireHarnessOwner(repoRoot, hash, owner string) error {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return fmt.Errorf("hunt hire: owner required to attach harness")
	}
	path, err := hireOwnerFile(repoRoot, hash)
	if err != nil {
		return err
	}
	path, err = hireOwnerSinkPath(path)
	if err != nil {
		return err
	}
	raw, rerr := os.ReadFile(path)
	if rerr != nil {
		return fmt.Errorf("hunt hire: harness_hash is not bound to this owner — upload or build first")
	}
	got := strings.TrimSpace(string(raw))
	if got == "" || got != owner {
		return fmt.Errorf("hunt hire: harness_hash is bound to another owner")
	}
	return nil
}

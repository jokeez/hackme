package hunt

import (
	"fmt"
	"regexp"
	"strings"
)

// Local FindString allowlist (same file as path construction) for CodeQL path-injection.
var reHireOwnerHash = regexp.MustCompile(`^[a-f0-9]{8,128}$`)

func hireOwnerFile(repoRoot, hash string) (string, error) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	safeHash := reHireOwnerHash.FindString(hash)
	if safeHash == "" || safeHash != hash || !ValidHarnessHash(safeHash) {
		return "", fmt.Errorf("hunt hire: invalid harness_hash")
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	return SafeJoinUnder(repoRoot, ".cache", "hunt-hire-owners", safeHash)
}

func hireOwnerDir(repoRoot string) (string, error) {
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	return SafeJoinUnder(repoRoot, ".cache", "hunt-hire-owners")
}

// BindHireHarnessOwner records the payer that published or built a hire harness.
func BindHireHarnessOwner(repoRoot, hash, owner string) error {
	owner = strings.TrimSpace(owner)
	if owner == "" {
		return fmt.Errorf("hunt hire: owner required to bind harness")
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	path, err := hireOwnerFile(repoRoot, hash)
	if err != nil {
		return err
	}
	if raw, rerr := fsReadFileUnderRoot(repoRoot, path); rerr == nil {
		got := strings.TrimSpace(string(raw))
		if got != "" && got != owner {
			return fmt.Errorf("hunt hire: harness_hash is bound to another owner")
		}
		if got == owner {
			return nil
		}
	}
	dir, err := hireOwnerDir(repoRoot)
	if err != nil {
		return err
	}
	if err := fsMkdirAll(dir, 0o755); err != nil {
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
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	path, err := hireOwnerFile(repoRoot, hash)
	if err != nil {
		return err
	}
	raw, rerr := fsReadFileUnderRoot(repoRoot, path)
	if rerr != nil {
		return fmt.Errorf("hunt hire: harness_hash is not bound to this owner — upload or build first")
	}
	got := strings.TrimSpace(string(raw))
	if got == "" || got != owner {
		return fmt.Errorf("hunt hire: harness_hash is bound to another owner")
	}
	return nil
}

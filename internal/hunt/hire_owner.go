package hunt

import (
	"fmt"
	"os"
	"strings"
)

func hireOwnerFile(repoRoot, hash string) (string, error) {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if !ValidHarnessHash(hash) {
		return "", fmt.Errorf("hunt hire: invalid harness_hash")
	}
	if repoRoot == "" {
		repoRoot = RepoRoot()
	}
	return SafeJoinUnder(repoRoot, ".cache", "hunt-hire-owners", hash)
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
	if raw, rerr := os.ReadFile(path); rerr == nil {
		got := strings.TrimSpace(string(raw))
		if got != "" && got != owner {
			return fmt.Errorf("hunt hire: harness_hash is bound to another owner")
		}
		if got == owner {
			return nil
		}
	}
	if err := os.MkdirAll(parentDir(path), 0o755); err != nil {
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

func parentDir(path string) string {
	i := strings.LastIndex(path, string(os.PathSeparator))
	if i <= 0 {
		return path
	}
	return path[:i]
}

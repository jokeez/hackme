package hunt

// Customer Hunt CI: freeze a finished Hunt corpus under the payer token and
// replay a later commit pin. Responses never include corpus bytes, harness
// bytes, pin paths, or git URLs.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// RegressionOwner binds a frozen baseline to the Hunt campaign that paid for it.
// TokenHash is the campaign report-token hash. It is stored 0600 and never
// returned on a public response.
type RegressionOwner struct {
	CampaignID string `json:"campaign_id"`
	TokenHash  string `json:"token_hash"`
	GitURL     string `json:"git_url,omitempty"`
	Path       string `json:"path,omitempty"`
	SourceRel  string `json:"source_rel,omitempty"`
	Private    bool   `json:"private"`
}

// PublicRegressionBaseline is the customer-safe freeze/replay metadata.
func PublicRegressionBaseline(spec RegressionBaseline, owner *RegressionOwner) map[string]any {
	out := map[string]any{
		"id":            spec.ID,
		"campaign_id":   spec.CampaignID,
		"commit_sha":    spec.CommitSHA,
		"corpus_sha256": spec.CorpusSHA256,
		"corpus_files":  spec.CorpusFiles,
		"known_buckets": len(spec.KnownBuckets),
		"note":          spec.Note,
		"private_repo":  false,
	}
	if owner != nil {
		out["private_repo"] = owner.Private
		if owner.CampaignID != "" {
			out["campaign_id"] = owner.CampaignID
		}
	}
	return out
}

// WriteRegressionSeedCorpus stores unique campaign inputs under the node data dir
// so FreezeRegressionBaseline can copy them. Truncation fail-closes.
func WriteRegressionSeedCorpus(dataDir, name string, units [][]byte) (string, error) {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return "", fmt.Errorf("hunt regress: data dir required")
	}
	name = strings.TrimSpace(strings.ToLower(name))
	if !ValidBaselineID(name) {
		return "", fmt.Errorf("hunt regress: invalid seed corpus id")
	}
	if len(units) == 0 {
		return "", fmt.Errorf("hunt regress: corpus is empty")
	}
	store, err := RegressionStoreDir(dataDir)
	if err != nil {
		return "", err
	}
	dir, err := SafeJoinUnder(store, "seed-"+name)
	if err != nil {
		return "", err
	}
	if err := fsMkdirAll(store, 0o755); err != nil {
		return "", err
	}
	_ = fsRemoveAll(dir)
	if err := fsMkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	seen := map[string]struct{}{}
	total := 0
	n := 0
	for _, raw := range units {
		if len(raw) == 0 {
			continue
		}
		if len(raw) > regressMaxFileBytes {
			return "", fmt.Errorf("hunt regress: corpus file exceeds %d bytes", regressMaxFileBytes)
		}
		sum := sha256.Sum256(raw)
		sha := hex.EncodeToString(sum[:])
		if _, ok := seen[sha]; ok {
			continue
		}
		if n >= regressMaxFiles {
			return "", fmt.Errorf("hunt regress: corpus exceeds %d files", regressMaxFiles)
		}
		if total+len(raw) > regressMaxTotalBytes {
			return "", fmt.Errorf("hunt regress: corpus exceeds %d bytes", regressMaxTotalBytes)
		}
		dst, err := SafeJoinUnder(dir, sha)
		if err != nil {
			return "", err
		}
		if err := fsWriteFile(dst, raw, 0o644); err != nil {
			return "", err
		}
		seen[sha] = struct{}{}
		total += len(raw)
		n++
	}
	if n == 0 {
		_ = fsRemoveAll(dir)
		return "", fmt.Errorf("hunt regress: corpus is empty")
	}
	return dir, nil
}

// SaveRegressionOwner writes the payer binding next to the frozen baseline.
func SaveRegressionOwner(dataDir, baselineID string, owner RegressionOwner) error {
	baselineID = strings.TrimSpace(strings.ToLower(baselineID))
	if !ValidBaselineID(baselineID) {
		return fmt.Errorf("hunt regress: invalid baseline id")
	}
	owner.CampaignID = strings.TrimSpace(owner.CampaignID)
	owner.TokenHash = strings.ToLower(strings.TrimSpace(owner.TokenHash))
	if owner.CampaignID == "" || owner.TokenHash == "" {
		return fmt.Errorf("hunt regress: owner campaign and token hash required")
	}
	store, err := RegressionStoreDir(dataDir)
	if err != nil {
		return err
	}
	baseDir, err := SafeJoinUnder(store, baselineID)
	if err != nil {
		return err
	}
	path, err := SafeJoinUnder(baseDir, "owner.json")
	if err != nil {
		return err
	}
	raw, err := json.MarshalIndent(owner, "", "  ")
	if err != nil {
		return err
	}
	return fsWriteFile(path, raw, 0o600)
}

// OperatorSmokeBaselineIDs are hub smoke freezes that predate owner.json.
// Missing owner.json is CI-token readable only for these ids.
func OperatorSmokeBaselineIDs() []string {
	return []string{"ci-hunt-incomplete-sleep", "ci-hunt-smoke-lua-pay"}
}

// OperatorSmokeBaseline reports whether id is an allowlisted operator smoke freeze.
func OperatorSmokeBaseline(baselineID string) bool {
	baselineID = strings.TrimSpace(strings.ToLower(baselineID))
	for _, id := range OperatorSmokeBaselineIDs() {
		if baselineID == id {
			return true
		}
	}
	return false
}

// SaveRegressionOperator marks an admin-frozen baseline as operator-owned.
func SaveRegressionOperator(dataDir, baselineID string) error {
	baselineID = strings.TrimSpace(strings.ToLower(baselineID))
	if !ValidBaselineID(baselineID) {
		return fmt.Errorf("hunt regress: invalid baseline id")
	}
	store, err := RegressionStoreDir(dataDir)
	if err != nil {
		return err
	}
	baseDir, err := SafeJoinUnder(store, baselineID)
	if err != nil {
		return err
	}
	path, err := SafeJoinUnder(baseDir, "operator.json")
	if err != nil {
		return err
	}
	return fsWriteFile(path, []byte("{\"operator\":true}\n"), 0o600)
}

func regressionOperatorBound(baseDir string) bool {
	path, err := SafeJoinUnder(baseDir, "operator.json")
	if err != nil {
		return false
	}
	raw, err := fsReadFile(path)
	if err != nil {
		return false
	}
	return strings.Contains(string(raw), `"operator"`)
}

// RemoveRegressionBaseline deletes a freeze that failed owner bind.
func RemoveRegressionBaseline(dataDir, baselineID string) error {
	baselineID = strings.TrimSpace(strings.ToLower(baselineID))
	if !ValidBaselineID(baselineID) {
		return fmt.Errorf("hunt regress: invalid baseline id")
	}
	store, err := RegressionStoreDir(dataDir)
	if err != nil {
		return err
	}
	baseDir, err := SafeJoinUnder(store, baselineID)
	if err != nil {
		return err
	}
	return os.RemoveAll(baseDir)
}

// LoadRegressionOwner reads the payer binding. Missing owner.json fail-closes
// unless the baseline is an allowlisted operator smoke id or an admin freeze
// that wrote operator.json.
func LoadRegressionOwner(dataDir, baselineID string) (*RegressionOwner, error) {
	baselineID = strings.TrimSpace(strings.ToLower(baselineID))
	if !ValidBaselineID(baselineID) {
		return nil, fmt.Errorf("hunt regress: invalid baseline id")
	}
	store, err := RegressionStoreDir(dataDir)
	if err != nil {
		return nil, err
	}
	baseDir, err := SafeJoinUnder(store, baselineID)
	if err != nil {
		return nil, err
	}
	path, err := SafeJoinUnder(baseDir, "owner.json")
	if err != nil {
		return nil, err
	}
	raw, err := fsReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			if OperatorSmokeBaseline(baselineID) || regressionOperatorBound(baseDir) {
				return nil, nil
			}
			return nil, fmt.Errorf("hunt regress: owner binding required")
		}
		return nil, err
	}
	var owner RegressionOwner
	if err := json.Unmarshal(raw, &owner); err != nil {
		return nil, fmt.Errorf("hunt regress: owner binding invalid")
	}
	if strings.TrimSpace(owner.CampaignID) == "" || strings.TrimSpace(owner.TokenHash) == "" {
		return nil, fmt.Errorf("hunt regress: owner binding invalid")
	}
	return &owner, nil
}

// CustomerRepoRef is the commit pin a customer CI replay rebuilds.
type CustomerRepoRef struct {
	Commit  string
	GitURL  string
	Path    string
	HubOnly bool
}

// ValidateCustomerRepoRef fail-closes on a missing pin, traversal, or a hub
// filesystem path. Private trees stay on the customer node.
func ValidateCustomerRepoRef(ref CustomerRepoRef) (CustomerRepoRef, error) {
	commit, err := ValidateCommitSHA(ref.Commit)
	if err != nil {
		return CustomerRepoRef{}, fmt.Errorf("hunt regress: commit pin required")
	}
	ref.Commit = commit
	ref.GitURL = strings.TrimSpace(ref.GitURL)
	ref.Path = strings.TrimSpace(ref.Path)
	if strings.Contains(ref.Path, "..") || strings.ContainsRune(ref.Path, 0) {
		return CustomerRepoRef{}, fmt.Errorf("hunt regress: path traversal rejected")
	}
	if strings.Contains(ref.GitURL, "..") || strings.ContainsRune(ref.GitURL, 0) {
		return CustomerRepoRef{}, fmt.Errorf("hunt regress: git_url rejected")
	}
	if ref.HubOnly && ref.Path != "" {
		return CustomerRepoRef{}, fmt.Errorf("hunt regress: hub cannot pin a customer filesystem path")
	}
	if ref.GitURL == "" && ref.Path == "" {
		return CustomerRepoRef{}, fmt.Errorf("hunt regress: pin required (git_url + commit, or local path + commit on the customer node)")
	}
	if ref.GitURL != "" {
		if err := ValidateHireHubGitURL(ref.GitURL); err != nil {
			return CustomerRepoRef{}, err
		}
	}
	if ref.HubOnly && ref.GitURL == "" {
		return CustomerRepoRef{}, fmt.Errorf("hunt regress: hub replay requires an https git_url")
	}
	return ref, nil
}

// PinCustomerReplay checks out the requested commit for harness rebuild.
func PinCustomerReplay(ctx context.Context, repoRoot string, ref CustomerRepoRef) (*RepoPinResult, error) {
	ref, err := ValidateCustomerRepoRef(ref)
	if err != nil {
		return nil, err
	}
	return PinRepoCommit(ctx, repoRoot, RepoPinRequest{GitURL: ref.GitURL, Path: ref.Path, Ref: ref.Commit}, ref.Commit)
}

// SourceRelFromHuntConfig returns the inventory harness path stored on a Hunt.
func SourceRelFromHuntConfig(cfg map[string]any) string {
	if cfg == nil {
		return ""
	}
	for _, key := range []string{"hunt_source_rel", "source_rel", "hunt_hire_source_rel"} {
		if v := strings.TrimSpace(cfgString(cfg, key)); v != "" {
			return v
		}
	}
	return ""
}

// CommitFromHuntConfig returns the Hunt commit pin when present.
func CommitFromHuntConfig(cfg map[string]any) string {
	if cfg == nil {
		return ""
	}
	for _, key := range []string{"hunt_commit", "hunt_pin_sha", "commit"} {
		if v := strings.TrimSpace(cfgString(cfg, key)); v != "" {
			return v
		}
	}
	return ""
}

// GitURLFromHuntConfig returns the Hunt git URL when the payer node stored one.
func GitURLFromHuntConfig(cfg map[string]any) string {
	if cfg == nil {
		return ""
	}
	return strings.TrimSpace(cfgString(cfg, "hunt_git_url"))
}

// PathFromHuntConfig returns a local pin path stored on the customer node.
func PathFromHuntConfig(cfg map[string]any) string {
	if cfg == nil {
		return ""
	}
	for _, key := range []string{"hunt_pin_path", "hunt_inventory_root", "hunt_inventory_path"} {
		if v := strings.TrimSpace(cfgString(cfg, key)); v != "" {
			return v
		}
	}
	return ""
}

// TokenHashHex is SHA-256 of a payer report token, matching the campaign store.
func TokenHashHex(token string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(token)))
	return hex.EncodeToString(sum[:])
}

// CustomerReplaySpec copies a frozen baseline onto a newly pinned tree.
func CustomerReplaySpec(spec RegressionBaseline, pin *RepoPinResult, commit, sourceRel string) (RegressionBaseline, error) {
	if pin == nil || strings.TrimSpace(pin.Path) == "" {
		return spec, fmt.Errorf("hunt regress: pin failed")
	}
	spec.CommitSHA = commit
	if strings.TrimSpace(sourceRel) != "" {
		spec.SourceRel = sourceRel
		spec.HarnessSource = "inventory"
		spec.PinPath = pin.Path
	}
	if spec.HarnessSource == "inventory" {
		if _, err := resolveInventorySource(pin.Path, spec.SourceRel); err != nil {
			return spec, err
		}
		spec.PinPath = pin.Path
	}
	return spec, nil
}

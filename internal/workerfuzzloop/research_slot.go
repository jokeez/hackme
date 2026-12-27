package workerfuzzloop

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/hunt"
	"hackme/internal/netutil"
	"hackme/internal/poolfuzz"
	"hackme/internal/poolsync"
)

// ResearchSlotConfig is the hybrid worker-local libFuzzer persist window (Stage D).
// Default ON for Hunt claims (same escape-hatch pattern as HybridFuzzEnabled).
// Missing clang/LF soft-skips without failing Dig/Hunt submit.
// Does not enable HACKME_POOL_SEED_FROM_RESEARCH (customer Dig seed feed stays OFF).
type ResearchSlotConfig struct {
	Enabled       bool
	AllowDig      bool // HACKME_WORKER_RESEARCH_SLOT_DIG (default off)
	WindowSec     int  // short local LF persist window
	MaxDeltaFiles int
	TargetID      string // HACKME_WORKER_RESEARCH_TARGET override; Hunt uses claim target
}

// ResearchSlotFromEnv reads HACKME_WORKER_RESEARCH_SLOT.
// Empty / unset → enabled (hybrid fleet default). Explicit 0|false|no|off → disabled.
func ResearchSlotFromEnv() ResearchSlotConfig {
	cfg := ResearchSlotConfig{
		WindowSec:     EnvInt("HACKME_WORKER_RESEARCH_WINDOW_SEC", 30),
		MaxDeltaFiles: EnvInt("HACKME_WORKER_RESEARCH_MAX_DELTA", 32),
		TargetID:      strings.TrimSpace(os.Getenv("HACKME_WORKER_RESEARCH_TARGET")),
	}
	v := strings.TrimSpace(os.Getenv("HACKME_WORKER_RESEARCH_SLOT"))
	if v == "" {
		cfg.Enabled = true
	} else {
		cfg.Enabled = !Falsy(v)
	}
	cfg.AllowDig = Truthy(os.Getenv("HACKME_WORKER_RESEARCH_SLOT_DIG"))
	if cfg.WindowSec < 5 {
		cfg.WindowSec = 5
	}
	if cfg.WindowSec > 120 {
		cfg.WindowSec = 120
	}
	if cfg.MaxDeltaFiles < 1 {
		cfg.MaxDeltaFiles = 1
	}
	if cfg.MaxDeltaFiles > 256 {
		cfg.MaxDeltaFiles = 256
	}
	return cfg
}

// ResearchSlotResult is the outcome of a local research window.
type ResearchSlotResult struct {
	Ran           bool
	CorpusDeltas  int
	Crashes       int
	Findings      int
	SkippedReason string
	Err           string
}

// ResearchSlotRun is optional wiring for a claim (lease still held).
type ResearchSlotRun struct {
	Config     ResearchSlotConfig
	CoordURL   string
	Token      string
	WorkerID   string
	MinerAddr  string
	HTTPClient *http.Client
	Claim      ClaimResp
	RepoRoot   string
	Priv       ed25519.PrivateKey
	PubHex     string
}

// researchLFRunner runs a bounded persistent LF session. Overridable in tests.
var researchLFRunner = defaultResearchLFRunner

func defaultResearchLFRunner(ctx context.Context, repoRoot, targetID string, wallSec int) (int, error) {
	return hunt.RunPersistentLibFuzzerSession(ctx, repoRoot, targetID, wallSec)
}

// MaybeRunResearchSlot runs a bounded LF persist window and submits corpus deltas +
// crash artifacts to the coordinator (lease-bound). Hunt hybrid default ON.
func MaybeRunResearchSlot(ctx context.Context, run ResearchSlotRun) ResearchSlotResult {
	cfg := run.Config
	if !cfg.Enabled {
		return ResearchSlotResult{SkippedReason: "disabled"}
	}
	if err := ctx.Err(); err != nil {
		return ResearchSlotResult{SkippedReason: "ctx_done"}
	}
	huntClaim := IsHuntClaim(run.Claim)
	if !huntClaim && !cfg.AllowDig {
		return ResearchSlotResult{SkippedReason: "hunt_only"}
	}
	targetID := strings.TrimSpace(run.Claim.UpstreamTargetID)
	if targetID == "" {
		targetID = cfg.TargetID
	}
	if targetID == "" {
		return ResearchSlotResult{SkippedReason: "no_target"}
	}
	if strings.TrimSpace(run.CoordURL) == "" || strings.TrimSpace(run.WorkerID) == "" {
		return ResearchSlotResult{SkippedReason: "no_coord"}
	}
	if run.Claim.CampaignID == "" || run.Claim.ItemID <= 0 {
		return ResearchSlotResult{SkippedReason: "no_lease_bind"}
	}

	repoRoot := strings.TrimSpace(run.RepoRoot)
	if repoRoot == "" {
		repoRoot = hunt.RepoRoot()
	}
	corpusDir := hunt.PersistentLibFuzzerCorpusDir(repoRoot, targetID)
	before, err := snapshotCorpusHashes(corpusDir)
	if err != nil {
		// Empty dir is fine — session may create it.
		before = map[string]string{}
	}
	// Crash artifacts live under .hunt-run, which the corpus snapshot skips.
	// Without this, a failed wipe re-uploads the same crash every window.
	if crashBefore, cerr := snapshotHuntCrashHashes(corpusDir); cerr == nil {
		for k, v := range crashBefore {
			before[".hunt-crash:"+k] = v
		}
	}

	if _, err := researchLFRunner(ctx, repoRoot, targetID, cfg.WindowSec); err != nil {
		// LF missing / harness build failure: skip without failing the claim path.
		return ResearchSlotResult{SkippedReason: "lf_session", Err: err.Error()}
	}

	deltas, crashes, err := collectResearchDelta(corpusDir, before, cfg.MaxDeltaFiles)
	if err != nil {
		return ResearchSlotResult{SkippedReason: "collect", Err: err.Error()}
	}
	if len(deltas) == 0 && len(crashes) == 0 {
		return ResearchSlotResult{Ran: true, SkippedReason: "no_delta"}
	}

	ns := poolfuzz.ResearchNamespaceForTarget(targetID)
	cl := run.HTTPClient
	if cl == nil {
		cl = netutil.HTTPClientPoolOriginDial(HTTPTimeoutFromEnv())
	}
	accepted, findings, crashesRejected, upErr := uploadResearchCorpusDelta(ctx, cl, run.CoordURL, run.Token, run.WorkerID, run.MinerAddr,
		run.Claim.CampaignID, run.Claim.ItemID, ns, deltas, crashes, "libfuzzer", hunt.LibFuzzerVersionHint(), run.Priv, run.PubHex)
	if upErr != nil {
		return ResearchSlotResult{
			Ran: true, CorpusDeltas: len(deltas), Crashes: len(crashes),
			SkippedReason: "upload", Err: upErr.Error(),
		}
	}
	// Mark sent crashes only when the coordinator rejected none. A rejected
	// artifact stays unmarked so the next session can retry it. Replay errors
	// and terminal rejects currently share crashes_rejected.
	if len(crashes) > 0 && crashesRejected == 0 {
		_ = hunt.NoteUploadedCrashBytes(corpusDir, crashes)
	}
	return ResearchSlotResult{
		Ran:          true,
		CorpusDeltas: accepted,
		Crashes:      len(crashes),
		Findings:     findings,
	}
}

func snapshotCorpusHashes(dir string) (map[string]string, error) {
	if !hunt.CorpusPathConfined(dir, dir) {
		return nil, fmt.Errorf("research corpus dir escapes root")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(ents))
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		b, err := hunt.ReadRegularCorpusFileUnder(dir, p, 1<<20)
		if err != nil || len(b) == 0 {
			continue
		}
		sum := sha256.Sum256(b)
		out[e.Name()] = hex.EncodeToString(sum[:])
	}
	return out, nil
}

// snapshotHuntCrashHashes hashes regular files under corpusDir/.hunt-run/crashes
// (and sibling crash/artifacts dirs) keyed by content hex. Used to mark pre-lease
// artifacts so collectEngineDelta can drop them if the session wipe fails.
func snapshotHuntCrashHashes(corpusDir string) (map[string]string, error) {
	if !hunt.CorpusPathConfined(corpusDir, corpusDir) {
		return nil, fmt.Errorf("research corpus dir escapes root")
	}
	runRoot := filepath.Join(corpusDir, ".hunt-run")
	out := map[string]string{}
	// Only contents that already made a delta are "known". A crash the 8-file
	// upload cap left behind is not known, so the next delta can still send it.
	uploaded := hunt.UploadedCrashHashes(corpusDir)
	for _, sub := range []string{"crashes", "crash", "artifacts"} {
		dir := filepath.Join(runRoot, sub)
		if st, lerr := os.Lstat(dir); lerr != nil || st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			continue
		}
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == "README.txt" {
				continue
			}
			p := filepath.Join(dir, e.Name())
			b, err := hunt.ReadRegularCorpusFileUnder(corpusDir, p, 65536)
			if err != nil || len(b) == 0 {
				continue
			}
			sum := sha256.Sum256(b)
			hexSum := hex.EncodeToString(sum[:])
			if _, ok := uploaded[hexSum]; !ok {
				continue
			}
			out[hexSum] = hexSum
		}
	}
	return out, nil
}

func collectResearchDelta(dir string, before map[string]string, maxFiles int) (seeds []fuzzengine.PoolCorpusSeed, crashes [][]byte, err error) {
	if !hunt.CorpusPathConfined(dir, dir) {
		return nil, nil, nil
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, nil
		}
		return nil, nil, err
	}
	if maxFiles < 1 {
		maxFiles = 32
	}
	seenSeed := map[string]struct{}{}
	seenCrash := map[string]struct{}{}
	type seedHit struct {
		mod time.Time
		b   []byte
	}
	var hits []seedHit
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		name := e.Name()
		low := strings.ToLower(name)
		p := filepath.Join(dir, name)
		b, rerr := hunt.ReadRegularCorpusFileUnder(dir, p, 65536)
		if rerr != nil || len(b) == 0 {
			continue
		}
		sum := sha256.Sum256(b)
		h := hex.EncodeToString(sum[:])
		if strings.HasPrefix(low, "crash-") || strings.HasPrefix(low, "oom-") || strings.HasPrefix(low, "timeout-") ||
			strings.HasPrefix(low, "leak-") {
			// Mirror seed dedupe: unchanged/pre-lease crash-* must not re-upload.
			// A seed that shares these bytes is not a crash snapshot.
			if _, ok := seenCrash[h]; ok {
				continue
			}
			if prev, ok := before[name]; ok && prev == h {
				continue
			}
			if crashSnapshotKnown(before, h) {
				continue
			}
			seenCrash[h] = struct{}{}
			if len(crashes) < 16 {
				crashes = append(crashes, append([]byte(nil), b...))
			}
			continue
		}
		if _, ok := seenSeed[h]; ok {
			continue
		}
		if prev, ok := before[name]; ok && prev == h {
			continue
		}
		dup := false
		for _, old := range before {
			if old == h {
				dup = true
				break
			}
		}
		if dup || trivialCorpusUnit(b) {
			continue
		}
		seenSeed[h] = struct{}{}
		info, _ := e.Info()
		mod := time.Time{}
		if info != nil {
			mod = info.ModTime()
		}
		hits = append(hits, seedHit{mod: mod, b: append([]byte(nil), b...)})
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].mod.After(hits[j].mod) })
	if len(hits) > maxFiles {
		hits = hits[:maxFiles]
	}
	for _, h := range hits {
		seeds = append(seeds, fuzzengine.PoolCorpusSeed{
			Input:      fuzzengine.PackInputBytesToU64(h.b),
			InputBytes: h.b,
			Energy:     2,
		})
	}
	// LF artifacts live under .hunt-run/crashes/ (dot-dir skipped above).
	if len(crashes) < 16 {
		crashRoot := filepath.Join(dir, ".hunt-run")
		for _, p := range hunt.ListCrashArtifactPaths(crashRoot, 16-len(crashes)) {
			b, rerr := hunt.ReadRegularCorpusFileUnder(crashRoot, p, 65536)
			if rerr != nil || len(b) == 0 {
				continue
			}
			sum := sha256.Sum256(b)
			h := hex.EncodeToString(sum[:])
			if _, ok := seenCrash[h]; ok || crashSnapshotKnown(before, h) {
				continue
			}
			seenCrash[h] = struct{}{}
			crashes = append(crashes, b)
			if len(crashes) >= 16 {
				break
			}
		}
	}
	return seeds, crashes, nil
}

func uploadResearchCorpusDelta(ctx context.Context, cl *http.Client, base, token, workerID, minerAddr, campaignID string, itemID int64, namespace string, seeds []fuzzengine.PoolCorpusSeed, crashes [][]byte, huntEngine, engineVersion string, priv ed25519.PrivateKey, pubHex string) (accepted, findings, crashesRejected int, err error) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	payloadSeeds := make([]map[string]any, 0, len(seeds))
	for _, s := range seeds {
		payloadSeeds = append(payloadSeeds, map[string]any{
			"input_u64":   s.Input,
			"input_bytes": base64.StdEncoding.EncodeToString(s.InputBytes),
			"energy":      s.Energy,
			"edge":        s.Edge,
			"path":        s.Path,
		})
	}
	crashB64 := make([]string, 0, len(crashes))
	for _, c := range crashes {
		crashB64 = append(crashB64, base64.StdEncoding.EncodeToString(c))
	}
	marshal := func(seeds []map[string]any) ([]byte, error) {
		body := map[string]any{
			"worker_id":      workerID,
			"campaign_id":    campaignID,
			"item_id":        itemID,
			"namespace":      namespace,
			"miner_address":  minerAddr,
			"hunt_engine":    strings.TrimSpace(huntEngine),
			"engine_version": strings.TrimSpace(engineVersion),
			"seeds":          seeds,
			"crashes":        crashB64,
		}
		signSeeds := make([]poolfuzz.CorpusDeltaSeedSign, 0, len(seeds))
		for _, s := range seeds {
			signSeeds = append(signSeeds, poolfuzz.CorpusDeltaSeedSign{
				InputU64:   jsonU64(s["input_u64"]),
				InputBytes: jsonString(s["input_bytes"]),
				Energy:     jsonInt(s["energy"]),
				Edge:       jsonInt(s["edge"]),
				Path:       jsonInt(s["path"]),
			})
		}
		if crashB64 == nil {
			crashB64 = []string{}
		}
		attachCorpusPoP(body, "corpus_delta", workerID, campaignID, itemID, poolfuzz.CorpusDeltaSignBody{
			Namespace: strings.TrimSpace(namespace), HuntEngine: strings.TrimSpace(huntEngine), EngineVersion: strings.TrimSpace(engineVersion),
			Seeds: signSeeds, Crashes: crashB64,
		}, priv, pubHex, minerAddr)
		return json.Marshal(body)
	}
	body, err := marshal(payloadSeeds)
	if err != nil {
		return 0, 0, 0, err
	}
	dropped := 0
	for len(body) > poolfuzz.MaxCorpusDeltaBodyBytes && len(payloadSeeds) > 0 {
		payloadSeeds = payloadSeeds[:len(payloadSeeds)-1]
		dropped++
		body, err = marshal(payloadSeeds)
		if err != nil {
			return 0, 0, 0, err
		}
	}
	if len(body) > poolfuzz.MaxCorpusDeltaBodyBytes {
		return 0, 0, 0, fmt.Errorf("corpus_delta body %d exceeds limit %d", len(body), poolfuzz.MaxCorpusDeltaBodyBytes)
	}
	if dropped > 0 {
		fmt.Fprintf(os.Stderr, "corpus_delta: trimmed seeds kept=%d dropped=%d request_bytes=%d limit=%d campaign=%s item=%d\n",
			len(payloadSeeds), dropped, len(body), poolfuzz.MaxCorpusDeltaBodyBytes, campaignID, itemID)
	}
	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var acceptedN, findingsN, rejectedN int
	err = poolsync.RetryTransient(reqCtx, func() error {
		n, f, rejected, callErr := postCorpusDelta(reqCtx, cl, base, token, body)
		if callErr != nil {
			return callErr
		}
		acceptedN, findingsN, rejectedN = n, f, rejected
		return nil
	})
	if err != nil {
		return 0, 0, 0, err
	}
	return acceptedN, findingsN, rejectedN, nil
}

func postCorpusDelta(ctx context.Context, cl *http.Client, base, token string, body []byte) (accepted, findings, crashesRejected int, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/fuzz/work/corpus_delta", bytes.NewReader(body))
	if err != nil {
		return 0, 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("X-Hackme-Admin-Token", token)
	}
	res, err := cl.Do(req)
	if err != nil {
		return 0, 0, 0, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return 0, 0, 0, fmt.Errorf("corpus_delta HTTP %d: %s (request_bytes=%d)", res.StatusCode, strings.TrimSpace(string(raw)), len(body))
	}
	var wrap struct {
		OK              bool `json:"ok"`
		SeedsAccepted   int  `json:"seeds_accepted"`
		Findings        int  `json:"findings"`
		CrashesRejected int  `json:"crashes_rejected"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return 0, 0, 0, err
	}
	if !wrap.OK {
		return 0, 0, 0, fmt.Errorf("corpus_delta rejected: %s", strings.TrimSpace(string(raw)))
	}
	return wrap.SeedsAccepted, wrap.Findings, wrap.CrashesRejected, nil
}

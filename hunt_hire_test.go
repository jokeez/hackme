package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/hunt"
)

func hireHubApp(t *testing.T) (*app, string) {
	t.Helper()
	a, _ := newWalletTestApp(t)
	owner := chain.OrdersPrepaidNormalizeAddr(a.signer.Address())
	t.Setenv("HACKME_ORDERS_PUBLISH_TOKEN", "retry-fix-publish-token")
	t.Setenv("HACKME_POOL_ORDERS_PUBLISH_TOKEN", "retry-fix-publish-token")
	t.Setenv("HACKME_ORDERS_PREPAID_HUB_SECRET", "retry-fix-prepaid-hub-secret")
	t.Setenv("HACKME_CHAIN_MINTING_HUB", "1")
	t.Setenv("HACKME_COORDINATOR_ADMIN_TOKEN", "retry-fix-coord-admin")
	t.Setenv("HACKME_ALLOW_PRIVATE_EGRESS", "1")
	t.Setenv("HACKME_ESCROW_OPEN_V2_ACTIVATION_HEIGHT", "")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HACKME_REPO_ROOT", wd)
	chain.ResetEscrowOpenV2ActivationHeightForTest()
	t.Cleanup(chain.ResetEscrowOpenV2ActivationHeightForTest)

	var mu sync.Mutex
	blobs := map[string][]byte{}
	coord := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/fuzz/pool/hunt/harness") {
			hash := strings.TrimPrefix(r.URL.Path, "/api/fuzz/pool/hunt/harness")
			hash = strings.Trim(hash, "/")
			switch r.Method {
			case http.MethodPost:
				body, _ := io.ReadAll(io.LimitReader(r.Body, hunt.CoordinatorHarnessUploadMaxBytes+1))
				h := strings.TrimSpace(r.Header.Get("X-Hackme-Harness-Hash"))
				if h == "" {
					h = hash
				}
				mu.Lock()
				blobs[h] = append([]byte(nil), body...)
				mu.Unlock()
				sum := sha256.Sum256(body)
				w.Header().Set("X-Hackme-Content-SHA256", hex.EncodeToString(sum[:]))
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true}`))
				return
			case http.MethodHead, http.MethodGet:
				mu.Lock()
				body, ok := blobs[hash]
				mu.Unlock()
				if !ok {
					http.NotFound(w, r)
					return
				}
				sum := sha256.Sum256(body)
				w.Header().Set("X-Hackme-Content-SHA256", hex.EncodeToString(sum[:]))
				if r.Method == http.MethodGet {
					_, _ = w.Write(body)
				}
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"orders_owner_secret":"retry-fix-owner-secret"}`))
	}))
	t.Cleanup(coord.Close)
	t.Setenv("HACKME_POOL_COORDINATOR_URL", coord.URL)
	t.Setenv("HACKME_COORDINATOR_URL", coord.URL)
	seedPrepaid(t, a, owner, 80)
	a.dataDir = t.TempDir()

	prevPin := hunt.HirePinCommit
	prevBuild := hunt.HireBuild
	t.Cleanup(func() {
		hunt.HirePinCommit = prevPin
		hunt.HireBuild = prevBuild
	})
	return a, owner
}

func hireBuildBody() map[string]any {
	return map[string]any{
		"title":           "hire-packet",
		"package":         "hunt_harness",
		"commit":          "deadbeefcafebabe000000000000000000000000",
		"target_desc":     "fuzz the packet parser in fuzz/target.c",
		"source_rel":      "fuzz/target.c",
		"template_accept": true,
		"budget_hmc":      20,
		"repo":            map[string]any{"git_url": "https://github.com/example/repo.git"},
	}
}

func stubHireBuildOK(t *testing.T, blob []byte) {
	t.Helper()
	sum := sha256.Sum256(blob)
	hash := hex.EncodeToString(sum[:16])
	hunt.HirePinCommit = func(ctx context.Context, repoRoot string, req hunt.RepoPinRequest, commit string) (*hunt.RepoPinResult, error) {
		return &hunt.RepoPinResult{Path: t.TempDir(), GitURL: req.GitURL, Ref: commit, CommitSHA: commit, PinnedAt: 1}, nil
	}
	hunt.HireBuild = func(ctx context.Context, repoRoot string, req hunt.HarnessBuildRequest) (*hunt.HarnessBuildResult, error) {
		cache, err := hunt.SafeCacheFile(repoRoot, "hunt-harness", hash, "bin")
		if err != nil {
			return nil, err
		}
		if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
			return nil, err
		}
		if err := hunt.SafeWriteFileUnder(repoRoot, cache, blob, 0o755); err != nil {
			return nil, err
		}
		return &hunt.HarnessBuildResult{HarnessHash: hash, BinaryPath: cache, SourceRel: req.SourceRel, PinSHA: "deadbeefcafebabe000000000000000000000000", BuildOK: true}, nil
	}
}

func TestPaidHubHuntHireCreateDebitsPrepaid(t *testing.T) {
	a, owner := hireHubApp(t)
	stubHireBuildOK(t, []byte("hire-harness-bytes-ok"))
	before := prepaidHMC(t, a, owner)
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", hireBuildBody(), "hunt-hire-paid-once")
	if rec.Code != http.StatusOK {
		t.Fatalf("paid hub hire create: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created["product"] != "hunt_harness" {
		t.Fatalf("product=%v body=%s", created["product"], rec.Body.String())
	}
	if created["customer_report_token"] == nil || created["customer_report_token"] == "" {
		t.Fatalf("missing report token: %s", rec.Body.String())
	}
	if created["automatic"] != false {
		t.Fatalf("must not claim automatic synthesis: %s", rec.Body.String())
	}
	body := rec.Body.String()
	for _, leak := range []string{"github.com/example/repo.git", "fuzz/target.c", "/tmp/"} {
		if strings.Contains(body, leak) {
			t.Fatalf("create response leaked %q: %s", leak, body)
		}
	}
	after := prepaidHMC(t, a, owner)
	if after >= before-0.01 {
		t.Fatalf("paid hire did not debit prepaid: before=%.4f after=%.4f", before, after)
	}
}

func TestPaidHubHuntHireDenyWithoutAuthOrPayment(t *testing.T) {
	a, owner := hireHubApp(t)
	stubHireBuildOK(t, []byte("hire-harness-bytes-auth"))
	raw, _ := json.Marshal(hireBuildBody())

	unauth := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", bytes.NewReader(raw))
	unauth.Header.Set("Content-Type", "application/json")
	unauthRec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("missing publish token: %d %s", unauthRec.Code, unauthRec.Body.String())
	}

	seedPrepaid(t, a, owner, 0)
	broke := postHubPool(t, a, owner, "/api/orders/pool/hunt", hireBuildBody(), "hunt-hire-broke")
	if broke.Code == http.StatusOK {
		t.Fatalf("unpaid hire must fail closed: %s", broke.Body.String())
	}
}

func TestPaidHuntHirePrivateReportRequiresToken(t *testing.T) {
	a, owner := hireHubApp(t)
	stubHireBuildOK(t, []byte("hire-harness-bytes-report"))
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", hireBuildBody(), "hunt-hire-private-report")
	if rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	camp, _ := created["campaign"].(map[string]any)
	id, _ := camp["id"].(string)
	if id == "" {
		t.Fatalf("missing id: %s", rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/api/fuzz/campaigns/"+id+"/report?format=json", nil)
	out := httptest.NewRecorder()
	a.handleFuzzCampaigns(out, req)
	if out.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated hire report: %d %s", out.Code, out.Body.String())
	}
}

func TestPaidHuntHireRejectsPathTraversalAndMissingPin(t *testing.T) {
	a, owner := hireHubApp(t)
	stubHireBuildOK(t, []byte("hire-harness-bytes-path"))

	missing := hireBuildBody()
	delete(missing, "commit")
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", missing, "hunt-hire-missing-pin")
	if rec.Code == http.StatusOK {
		t.Fatalf("missing pin sold: %s", rec.Body.String())
	}

	trav := hireBuildBody()
	trav["source_rel"] = "../etc/passwd"
	rec = postHubPool(t, a, owner, "/api/orders/pool/hunt", trav, "hunt-hire-traversal")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "passwd") {
		t.Fatalf("error leaked path: %s", rec.Body.String())
	}

	pathBody := hireBuildBody()
	pathBody["repo"] = map[string]any{"path": "/tmp/customer-only-repo"}
	rec = postHubPool(t, a, owner, "/api/orders/pool/hunt", pathBody, "hunt-hire-customer-path")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("customer path status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPaidHuntHireBuildFailureDoesNotDebit(t *testing.T) {
	a, owner := hireHubApp(t)
	hunt.HirePinCommit = func(ctx context.Context, repoRoot string, req hunt.RepoPinRequest, commit string) (*hunt.RepoPinResult, error) {
		return &hunt.RepoPinResult{Path: t.TempDir(), GitURL: req.GitURL, Ref: commit, CommitSHA: commit}, nil
	}
	hunt.HireBuild = func(ctx context.Context, repoRoot string, req hunt.HarnessBuildRequest) (*hunt.HarnessBuildResult, error) {
		return nil, io.ErrUnexpectedEOF
	}
	before := prepaidHMC(t, a, owner)
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", hireBuildBody(), "hunt-hire-build-fail")
	if rec.Code == http.StatusOK {
		t.Fatalf("build failure sold: %s", rec.Body.String())
	}
	after := prepaidHMC(t, a, owner)
	if after < before-0.001 {
		t.Fatalf("build failure debited prepaid: before=%.4f after=%.4f", before, after)
	}
}

func TestPaidHuntHireSSRFGitURLRejected(t *testing.T) {
	a, owner := hireHubApp(t)
	t.Setenv("HACKME_ALLOW_PRIVATE_EGRESS", "0")
	body := hireBuildBody()
	body["repo"] = map[string]any{"git_url": "https://127.0.0.1/private.git"}
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", body, "hunt-hire-ssrf")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ssrf status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPaidHuntHireUploadOversizedRejected(t *testing.T) {
	a, owner := hireHubApp(t)
	raw := bytes.Repeat([]byte("A"), int(hunt.CoordinatorHarnessUploadMaxBytes)+1)
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt/harness", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Hackme-Admin-Token", "retry-fix-publish-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	attachAppOwnerProofV2(t, a, req, owner)
	rec := httptest.NewRecorder()
	a.handleOrdersPoolAPI(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPaidHuntHireUploadThenAttach(t *testing.T) {
	a, owner := hireHubApp(t)
	blob := []byte("customer-built-hire-harness")
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt/harness", bytes.NewReader(blob))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Hackme-Admin-Token", "retry-fix-publish-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	attachAppOwnerProofV2(t, a, req, owner)
	up := httptest.NewRecorder()
	a.handleOrdersPoolAPI(up, req)
	if up.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", up.Code, up.Body.String())
	}
	var published map[string]any
	if err := json.Unmarshal(up.Body.Bytes(), &published); err != nil {
		t.Fatal(err)
	}
	hash, _ := published["harness_hash"].(string)
	sha, _ := published["harness_content_sha256"].(string)
	if hash == "" || sha == "" {
		t.Fatalf("upload missing hash: %s", up.Body.String())
	}
	prev := hunt.ProbeCoordinatorHarness
	t.Cleanup(func() { hunt.ProbeCoordinatorHarness = prev })
	hunt.ProbeCoordinatorHarness = func(ctx context.Context, h string) (bool, string) {
		if h == hash {
			return true, sha
		}
		return false, ""
	}
	body := map[string]any{
		"title":                  "hire-attach",
		"package":                "hunt_harness",
		"commit":                 "cafebabedeadbeef000000000000000000000000",
		"target_desc":            "customer uploaded one C harness",
		"harness_hash":           hash,
		"harness_content_sha256": sha,
		"budget_hmc":             20,
	}
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", body, "hunt-hire-attach")
	if rec.Code != http.StatusOK {
		t.Fatalf("attach create: %d %s", rec.Code, rec.Body.String())
	}
}

func TestHuntDiffConsumesHireHarnessHashes(t *testing.T) {
	a, owner := hireHubApp(t)
	left := []byte("hire-left-harness")
	right := []byte("hire-right-harness")
	put := func(blob []byte) (string, string) {
		sum := sha256.Sum256(blob)
		hash := hex.EncodeToString(sum[:])
		if err := hunt.PutHarnessArtifact(context.Background(), a.db, hash, blob, "hire"); err != nil {
			t.Fatal(err)
		}
		return hash, hex.EncodeToString(sum[:])
	}
	lh, ls := put(left)
	rh, rs := put(right)
	prevReplay := hunt.DiffReplayInput
	t.Cleanup(func() { hunt.DiffReplayInput = prevReplay })
	hunt.DiffReplayInput = func(ctx context.Context, harness string, input []byte) (hunt.DiffSideObs, error) {
		return hunt.DiffSideObs{}, nil
	}
	body := map[string]any{
		"title":                        "hire-diff",
		"package":                      "hunt_diff",
		"family":                       "hire_packet",
		"left_harness_hash":            lh,
		"right_harness_hash":           rh,
		"left_harness_content_sha256":  ls,
		"right_harness_content_sha256": rs,
		"left_commit":                  "deadbeefcafebabe",
		"right_commit":                 "cafebabedeadbeef",
		"inputs_hex":                   []string{"7b7d"},
		"budget_hmc":                   20,
	}
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", body, "hunt-hire-diff")
	if rec.Code != http.StatusOK {
		t.Fatalf("diff of hire hashes: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "github.com") {
		t.Fatalf("diff create leaked git url: %s", rec.Body.String())
	}
}

func TestPaidHuntHireOtherOwnerCannotAttach(t *testing.T) {
	a, owner := hireHubApp(t)
	blob := []byte("owner-bound-hire-harness")
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt/harness", bytes.NewReader(blob))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Hackme-Admin-Token", "retry-fix-publish-token")
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	attachAppOwnerProofV2(t, a, req, owner)
	up := httptest.NewRecorder()
	a.handleOrdersPoolAPI(up, req)
	if up.Code != http.StatusOK {
		t.Fatalf("upload: %d %s", up.Code, up.Body.String())
	}
	var published map[string]any
	if err := json.Unmarshal(up.Body.Bytes(), &published); err != nil {
		t.Fatal(err)
	}
	hash, _ := published["harness_hash"].(string)
	sha, _ := published["harness_content_sha256"].(string)
	prev := hunt.ProbeCoordinatorHarness
	t.Cleanup(func() { hunt.ProbeCoordinatorHarness = prev })
	hunt.ProbeCoordinatorHarness = func(ctx context.Context, h string) (bool, string) {
		if h == hash {
			return true, sha
		}
		return false, ""
	}
	other := "HMC-bbbbbbbbbbbbbbbb"
	seedPrepaid(t, a, other, 80)
	body := map[string]any{
		"title":                  "hire-attach-other",
		"package":                "hunt_harness",
		"commit":                 "cafebabedeadbeef000000000000000000000000",
		"target_desc":            "customer uploaded one C harness",
		"harness_hash":           hash,
		"harness_content_sha256": sha,
		"budget_hmc":             20,
	}
	rec := postHubPool(t, a, other, "/api/orders/pool/hunt", body, "hunt-hire-other-owner")
	if rec.Code == http.StatusOK {
		t.Fatalf("other owner attached private harness: %s", rec.Body.String())
	}
}

func TestPaidHuntHireRejectsSSHGitURL(t *testing.T) {
	a, owner := hireHubApp(t)
	body := hireBuildBody()
	body["repo"] = map[string]any{"git_url": "git@github.com:example/repo.git"}
	rec := postHubPool(t, a, owner, "/api/orders/pool/hunt", body, "hunt-hire-ssh")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ssh git_url status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHuntLiteStillRejectsHubGitURL(t *testing.T) {
	a := &app{}
	payload := map[string]any{
		"title":   "neg-lite-git",
		"package": "hunt_lite",
		"repo":    map[string]any{"git_url": "https://github.com/example/repo.git"},
	}
	body, _ := json.Marshal(payload)
	req := httptest.NewRequest(http.MethodPost, "/api/orders/pool/hunt", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	a.serveHuntCampaignCreatePoolHub(rec, req, "HMC-aabbccddeeff0011")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("lite git_url status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "published harness hashes") || strings.Contains(rec.Body.String(), "attach harness_hash") {
		t.Fatalf("lite git_url reject still presents published harness attach as a Start path: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "not a Start path") {
		t.Fatalf("lite git_url reject must say compiled harness attach is not a Start path: %s", rec.Body.String())
	}
}

package poolfuzz

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"hackme/internal/fuzzartifacts"
	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzingcli"
	"hackme/internal/fuzznative"
	"hackme/internal/fuzzreport"
	"hackme/internal/fuzzupstream"
	"hackme/internal/hunt"
	"hackme/internal/sandbox"
)

// Service runs distributed fuzz work queues on the coordinator SQLite DB.
type Service struct {
	DB      *sql.DB
	Settler Settler
	claimRR atomic.Uint64 // round-robin cursor across runnable campaigns

	schedMu        sync.Mutex
	schedCachedAt  time.Time
	schedCustomers []string
	schedOwners    map[string]string
	schedRest      []string

	// emptyClaimUntil is a short negative cache when Claim finds no work (cuts
	// stampede of SELECT sweeps under 429 no_fuzz_work).
	emptyClaimMu    sync.Mutex
	emptyClaimUntil time.Time

	tickRR atomic.Uint64 // round-robin cursor for Tick campaign batches

	// staleSweepN counts Tick calls; every Nth tick cancels zero-progress / expired-lease zombies.
	staleSweepN atomic.Uint64

	// settleStripes serializes pay enqueue and escrow finalize for a campaign.
	// Pending/unpaid reads in tryFinalizeEscrow are otherwise not atomic with the
	// last settle: a concurrent submit can enqueue Finalize before the pay row lands.
	settleStripes [32]sync.Mutex

	// testInjectBeforeFinalize runs inside the settle lock after the first
	// clear-to-finalize read and before the second. Tests use it to land a pay
	// in that window. Production leaves it nil.
	testInjectBeforeFinalize func(ctx context.Context, campaignID string)
}

type Campaign struct {
	ID            string
	CampaignType  string
	Status        string
	Title         string
	Description   string
	OwnerRef      string
	BudgetRuns    int
	BudgetSeconds int
	Config        map[string]any
	Summary       map[string]any
}

type ClaimedWork struct {
	WorkID               string
	CampaignID           string
	ItemID               int64
	InputN               uint64
	ActualInput          uint64
	InputBytes           []byte
	InputMode            string
	WasmCheckHex         string
	CheckSemantics       string
	DepthTier            string
	PerRunHMC            float64
	ExecPerUnit          int
	MaxInputBytes        int
	CoverageKind         string
	CorpusSeeds          []fuzzengine.PoolCorpusSeed
	CorpusSnapshotSHA256 string
	TaskClass            string
	WorkKind             string
	HarnessHash          string
	UpstreamTargetID     string
	HuntSource           string
	HuntPinPath          string
	HuntSourceRel        string
	HarnessFetchURL      string
	HarnessContentSHA256 string
	IterationsPerShard   int
	HuntDetectLeaks      bool
	// PowerMutCap / HavocDeepV28 / HavocDeepV210 are the mutation-scheduling values the worker
	// must replay with; sent on the claim so worker exec inputs stay identical
	// to the coordinator's verification replay.
	PowerMutCap   int
	HavocDeepV28  bool
	HavocDeepV210 bool
	// DigGPUMutators / CorpusExploreV2 gate SegmentExecInput the same way as the
	// campaign cfg; without claim propagation worker stream A ≠ coordinator stream B.
	DigGPUMutators  bool
	CorpusExploreV2 bool
	// SeedByteCorpus mirrors the campaign seed_byte_corpus (LF-imported or pack byte
	// seeds) onto the claim. Mutating execs walk the live pool snapshot when it has
	// rows; this pack is only the fallback base when that snapshot is empty, so the
	// worker must still rebuild cfg with the same pack or those fallback streams diverge.
	SeedByteCorpus []any
	// MutatorDict is the Dig/Hunt pack dictionary the worker must apply for SegmentExecInput
	// parity with coordinator replay (hex-decoded bytes).
	MutatorDict []byte
	// LibFuzzerDict is an AFL/libFuzzer dictionary text for coverage-engine -dict=.
	LibFuzzerDict []byte
	// IsCanary is coordinator-internal (challenge shard); not advertised on claim JSON.
	IsCanary bool
	// HuntEngine is libfuzzer|aflpp|byte for coverage-guided Hunt shards.
	HuntEngine string
	// EngineLeaseSec is the wall-clock lease window for coverage engines (0 = byte/L1).
	EngineLeaseSec int
	// EngineProfile is fleet|deep.
	EngineProfile string
}

type SubmitRequest struct {
	WorkerID         string
	MinerAddress     string
	WorkID           string
	CampaignID       string
	ItemID           int64
	InputN           uint64
	ActualInput      uint64
	InputBytes       []byte
	InputOriginalLen int
	CheckResult      int32
	DurationMS       int
	Trap             string
	SegmentExecDone  int
	// EdgesTouched is unique edge count from the worker segment when EdgesTouchedOK.
	// Dig may use it for CLEAN floor; Hunt coverage engines MUST NOT trust it for pay.
	EdgesTouched   int
	EdgesTouchedOK bool
	// HuntEngine / EngineVersion are advisory report fields from the worker.
	HuntEngine    string
	EngineVersion string
}

// RegisterCampaign upserts a pool-distributed fuzz campaign and marks it running.
func (s *Service) RegisterCampaign(ctx context.Context, c Campaign) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("poolfuzz: no database")
	}
	c.ID = strings.TrimSpace(c.ID)
	if c.ID == "" {
		return fmt.Errorf("poolfuzz: campaign id required")
	}
	cfg := fuzzengine.NormalizeCampaignConfig(c.Config, c.CampaignType)
	cfg["pool_distributed"] = true
	// When dig_package is explicit, finalize Dig depth even if the caller skipped HTTP create.
	// Tests that pin exec_per_unit omit dig_package and are left untouched.
	if !IsHuntCampaign(cfg) {
		if pkg := strings.TrimSpace(jsonString(cfg["dig_package"])); pkg != "" {
			pack := strings.TrimSpace(jsonString(cfg["guard_pack"]))
			if pack == "" {
				pack = strings.TrimSpace(jsonString(cfg["guard_name"]))
			}
			cfg = fuzzingcli.FinalizeDigCampaignConfig(cfg, pkg, pack, hunt.RepoRoot())
		}
	} else {
		// Old customer nodes omit hunt_engine; stamp fleet libfuzzer for lite/inventory
		// so claim/pay paths do not rely on worker inference alone.
		pkg := strings.TrimSpace(jsonString(cfg["hunt_package"]))
		if pkg == "" {
			pkg = strings.TrimSpace(jsonString(cfg["package"]))
		}
		hunt.ApplyCoverageEngineDefaults(cfg, pkg)
	}
	if _, ok := cfg["auto_runner"]; !ok {
		cfg["auto_runner"] = "0"
	}
	now := time.Now().Unix()
	status := strings.TrimSpace(strings.ToLower(c.Status))
	if status == "" {
		status = "running"
	}
	summary := map[string]any{
		"fuzz_engine": fuzzengine.MetaFromConfig(cfg),
		"pool":        true,
	}
	// BEGIN IMMEDIATE serializes concurrent first-publish: owner_ref never hijacked,
	// prepaid_attested / orders_owner_secret_hash never wiped by a racing UPSERT.
	conn, err := s.DB.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
		}
	}()
	var existingCfgJSON, existingStatus string
	var prevBudgetRuns int
	qerr := conn.QueryRowContext(ctx,
		`SELECT COALESCE(status,''), COALESCE(config_json,'{}'), COALESCE(budget_runs,0) FROM fuzz_campaigns WHERE id=?`, c.ID).
		Scan(&existingStatus, &existingCfgJSON, &prevBudgetRuns)
	if qerr != nil && qerr != sql.ErrNoRows {
		return qerr
	}
	if qerr == sql.ErrNoRows {
		prevBudgetRuns = 0
		existingCfgJSON = "{}"
		existingStatus = ""
	}
	// A finished campaign must not be reopened by a later register. That upsert
	// used to zero completed_at, replace the summary, and let EnsureWorkItems spend
	// the budget again.
	switch strings.TrimSpace(strings.ToLower(existingStatus)) {
	case "completed", "rollback_failed", "rollback_blocked":
		// Cancelled stays reopenable: pool resync registers it as running again.
		// Completed and a failed escrow undo must not be spent a second time.
		return nil
	}
	// Fresh prepaid stamp binds attested budget caps so admin UPSERT cannot raise unpaid work.
	if configTruthyAny(cfg, "prepaid_attested") {
		if configIntLoose(cfg, "prepaid_attest_budget_runs") <= 0 && c.BudgetRuns > 0 {
			cfg["prepaid_attest_budget_runs"] = c.BudgetRuns
		}
		if configFloatLoose(cfg, "prepaid_attest_budget_hmc") <= 0 {
			if hmc := configFloatLoose(cfg, "budget_hmc"); hmc > 0 {
				cfg["prepaid_attest_budget_hmc"] = hmc
			}
		}
	}
	// Dig corpus namespaces are tenant-scoped. The verified campaign owner always
	// wins: a customer-supplied config owner_ref must not import another tenant.
	if own := strings.TrimSpace(c.OwnerRef); own != "" {
		if cfg == nil {
			cfg = map[string]any{}
		}
		cfg["owner_ref"] = own
	}
	merged := mergeRegisterConfig(cfg, parseConfigJSON(existingCfgJSON), c.BudgetRuns, prevBudgetRuns)
	if IsHuntCampaign(merged) {
		// Stamp from path hints first so inventory stays payer-only, then drop
		// the tree locations. Coordinator replay uses the published harness hash.
		hunt.StampPrivateRepoBoundary(merged)
		hunt.StripCoordinatorRepoPaths(merged)
	}
	mergedCfgJSON := marshalConfigJSON(merged)
	_, err = conn.ExecContext(ctx,
		`INSERT INTO fuzz_campaigns
		 (id, campaign_type, status, title, description, owner_ref, task_id, target_ref,
		  budget_runs, budget_seconds, config_json, summary_json, created_at, started_at, completed_at)
		 VALUES (?, ?, ?, ?, ?, ?, '', '', ?, ?, ?, ?, ?, ?, 0)
		 ON CONFLICT(id) DO UPDATE SET
		   campaign_type=excluded.campaign_type,
		   status=excluded.status,
		   title=excluded.title,
		   description=excluded.description,
		   owner_ref=CASE WHEN TRIM(COALESCE(fuzz_campaigns.owner_ref,''))='' THEN excluded.owner_ref ELSE fuzz_campaigns.owner_ref END,
		   budget_runs=excluded.budget_runs,
		   budget_seconds=excluded.budget_seconds,
		   config_json=excluded.config_json,
		   summary_json=CASE
		     WHEN fuzz_campaigns.status IN ('running','planned','paused') THEN fuzz_campaigns.summary_json
		     ELSE excluded.summary_json
		   END,
		   completed_at=CASE WHEN excluded.status IN ('planned','running') THEN 0 ELSE fuzz_campaigns.completed_at END,
		   started_at=CASE WHEN fuzz_campaigns.started_at=0 THEN excluded.started_at ELSE fuzz_campaigns.started_at END`,
		c.ID, strings.TrimSpace(c.CampaignType), status, strings.TrimSpace(c.Title), strings.TrimSpace(c.Description),
		strings.TrimSpace(c.OwnerRef),
		c.BudgetRuns, c.BudgetSeconds, mergedCfgJSON, marshalSummaryJSON(summary), now, now)
	if err != nil {
		return err
	}
	if _, err := conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	s.invalidateSchedCache()
	// Seed work items once on register so claims do not need Tick-on-claim.
	// Orders publish campaigns must present prepaid_attested before work is enqueued
	// (mirror Dig node budget_hmc_required — no unpaid pool spam).
	if status == "running" || status == "planned" {
		if err := s.reconcileActiveCampaignWork(ctx, c.ID, now); err != nil {
			return err
		}
		seedWork := true
		if configTruthyAny(merged, "orders_publish") && !configTruthyAny(merged, "prepaid_attested") {
			seedWork = false
		}
		if seedWork {
			_ = s.EnsureWorkItems(ctx, c.ID, now)
		}
		if err := s.seedPoolCorpusFromConfig(ctx, c.ID, merged, now); err != nil {
			return err
		}
		if err := s.importNamespaceCorpus(ctx, c.ID, merged, now); err != nil {
			return err
		}
	}
	return nil
}

// mergeRegisterConfig keeps prepaid / owner-secret stamps from the stored row.
// prepaid_attested sticks only while new budget_runs / budget_hmc stay within the
// attested caps (blocks admin UPSERT from expanding unpaid pool work — PUB-02).
func mergeRegisterConfig(incoming, existing map[string]any, newBudgetRuns, prevBudgetRuns int) map[string]any {
	out := map[string]any{}
	for k, v := range incoming {
		out[k] = v
	}
	if existing == nil {
		return out
	}
	freshPrepaid := configTruthyAny(incoming, "prepaid_attested")
	if freshPrepaid {
		// Incoming just re-attested — keep its caps (RegisterCampaign stamped them).
	} else if configTruthyAny(existing, "prepaid_attested") {
		attestedRuns := configIntLoose(existing, "prepaid_attest_budget_runs")
		attestedHMC := configFloatLoose(existing, "prepaid_attest_budget_hmc")
		newHMC := configFloatLoose(incoming, "budget_hmc")
		keep := true
		if attestedRuns > 0 && newBudgetRuns > attestedRuns {
			keep = false
		}
		if attestedHMC > 0 && newHMC > attestedHMC+1e-9 {
			keep = false
		}
		// Legacy rows without caps: drop stamp when budget_runs increases.
		if attestedRuns <= 0 && attestedHMC <= 0 && prevBudgetRuns > 0 && newBudgetRuns > prevBudgetRuns {
			keep = false
		}
		if keep {
			out["prepaid_attested"] = true
			if attestedRuns > 0 {
				out["prepaid_attest_budget_runs"] = attestedRuns
			}
			if attestedHMC > 0 {
				out["prepaid_attest_budget_hmc"] = attestedHMC
			}
			if fp := strings.TrimSpace(jsonString(existing["escrow_fingerprint"])); fp != "" {
				if strings.TrimSpace(jsonString(out["escrow_fingerprint"])) == "" {
					out["escrow_fingerprint"] = fp
				}
			}
		}
	}
	// First writer wins for owner secret hash (never rotate via racing UPSERT).
	if h := strings.TrimSpace(jsonString(existing["orders_owner_secret_hash"])); h != "" {
		out["orders_owner_secret_hash"] = h
	}
	if configTruthyAny(existing, "orders_publish") {
		out["orders_publish"] = true
	}
	return out
}

func configIntLoose(cfg map[string]any, key string) int {
	if cfg == nil {
		return 0
	}
	switch v := cfg[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case json.Number:
		n, _ := v.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(v))
		return n
	default:
		return 0
	}
}

func configFloatLoose(cfg map[string]any, key string) float64 {
	if cfg == nil {
		return 0
	}
	switch v := cfg[key].(type) {
	case float64:
		return v
	case float32:
		return float64(v)
	case int:
		return float64(v)
	case int64:
		return float64(v)
	case json.Number:
		n, _ := v.Float64()
		return n
	case string:
		n, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
		return n
	default:
		return 0
	}
}

func (s *Service) invalidateSchedCache() {
	if s == nil {
		return
	}
	s.schedMu.Lock()
	s.schedCachedAt = time.Time{}
	s.schedCustomers = nil
	s.schedOwners = nil
	s.schedRest = nil
	s.schedMu.Unlock()
	s.clearEmptyClaimCache()
}

// reconcileActiveCampaignWork fixes running/planned pool campaigns that cannot claim:
// completed_at set while still active, or all work cancelled after a re-register/resync.
func (s *Service) reconcileActiveCampaignWork(ctx context.Context, campaignID string, now int64) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("poolfuzz: no database")
	}
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return fmt.Errorf("poolfuzz: campaign id required")
	}
	var status string
	var budgetRuns int
	var completedAt int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT status, budget_runs, completed_at FROM fuzz_campaigns WHERE id=?`, campaignID).
		Scan(&status, &budgetRuns, &completedAt); err != nil {
		return err
	}
	st := strings.TrimSpace(strings.ToLower(status))
	if st != "planned" && st != "running" {
		return nil
	}
	var doneCnt int
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status='done'`, campaignID).Scan(&doneCnt)
	// Budget fully consumed with no claimable work → mark completed (Tick/repair path).
	if budgetRuns > 0 && doneCnt >= budgetRuns {
		var claimable int
		_ = s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM fuzz_work_items
			 WHERE campaign_id=?
			   AND (status='pending' OR status='replay_pending' OR (status='leased' AND lease_until>=?))`,
			campaignID, now).Scan(&claimable)
		if claimable == 0 {
			native, nerr := s.countOpenNativeWork(ctx, campaignID)
			if nerr != nil {
				return nerr
			}
			if native > 0 {
				return nil
			}
			return s.SetCampaignStatus(ctx, campaignID, "completed")
		}
		return nil
	}
	if completedAt != 0 {
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_campaigns SET completed_at=0 WHERE id=? AND status IN ('planned','running')`, campaignID); err != nil {
			return err
		}
	}
	var claimable int
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items
		 WHERE campaign_id=?
		   AND (status IN ('pending','replay_pending') OR (status='leased' AND lease_until < ?))`,
		campaignID, now).Scan(&claimable)
	if claimable > 0 {
		return nil
	}
	var cancelled int
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status='cancelled'`, campaignID).Scan(&cancelled)
	if cancelled == 0 {
		return nil
	}
	_, err := s.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items
		 SET status='pending', lease_owner='', lease_until=0, attempts=0, last_error='', updated_at=?
		 WHERE campaign_id=? AND status='cancelled'`,
		now, campaignID)
	return err
}

// RepairZombiePoolCampaigns scans active pool campaigns and reconciles claim queues.
func (s *Service) RepairZombiePoolCampaigns(ctx context.Context, limit int) (int, error) {
	if s == nil || s.DB == nil {
		return 0, fmt.Errorf("poolfuzz: no database")
	}
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id FROM fuzz_campaigns c
		 WHERE c.status IN ('planned','running')
		   AND json_extract(c.config_json, '$.pool_distributed') IN (1, 'true', '1')
		   AND (
		     c.completed_at != 0
		     OR (
		       COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status IN ('pending','leased','replay_pending')),0) = 0
		       AND COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='done'),0) >= c.budget_runs
		       AND c.budget_runs > 0
		     )
		     OR (
		       COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status IN ('pending','leased','replay_pending')),0) = 0
		       AND COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='cancelled'),0) > 0
		       AND COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='done'),0) < c.budget_runs
		     )
		   )
		 ORDER BY c.created_at ASC
		 LIMIT ?`, limit)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	now := time.Now().Unix()
	n := 0
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return n, err
		}
		if err := s.reconcileActiveCampaignWork(ctx, id, now); err != nil {
			return n, err
		}
		var st string
		_ = s.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&st)
		if strings.EqualFold(strings.TrimSpace(st), "running") || strings.EqualFold(strings.TrimSpace(st), "planned") {
			if err := s.EnsureWorkItems(ctx, id, now); err != nil {
				return n, err
			}
		}
		n++
	}
	return n, rows.Err()
}

// tryFinalizeEscrow enqueues Finalize only when no unpaid settle intents remain.
// The pending/unpaid reads and the Finalize enqueue share the campaign settle
// lock with submit, and the reads are repeated immediately before Finalize so a
// pay that lands in that window cannot close the escrow first.
func (s *Service) tryFinalizeEscrow(ctx context.Context, campaignID string) error {
	if s == nil {
		return nil
	}
	return s.withCampaignSettle(campaignID, func() error {
		return s.tryFinalizeEscrowLocked(ctx, campaignID)
	})
}

// withCampaignSettle runs fn while holding the per-campaign settle lock.
// Submit, hunt replay, lease-churn force-complete, and deferred bounty all
// take this lock across the pay enqueue and the finalize decision.
func (s *Service) withCampaignSettle(campaignID string, fn func() error) error {
	if fn == nil {
		return nil
	}
	if s == nil {
		return fn()
	}
	mu := s.campaignSettleMu(campaignID)
	mu.Lock()
	defer mu.Unlock()
	return fn()
}

func (s *Service) campaignSettleMu(campaignID string) *sync.Mutex {
	var h uint32 = 2166136261
	for i := 0; i < len(campaignID); i++ {
		h ^= uint32(campaignID[i])
		h *= 16777619
	}
	return &s.settleStripes[h%uint32(len(s.settleStripes))]
}

// tryFinalizeEscrowLocked is tryFinalizeEscrow for callers that already hold
// the campaign settle lock. It must not call tryFinalizeEscrow (the mutex is
// not re-entrant).
func (s *Service) tryFinalizeEscrowLocked(ctx context.Context, campaignID string) error {
	if s == nil || s.Settler == nil {
		return nil
	}
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return nil
	}
	clear, err := s.escrowClearToFinalize(ctx, campaignID)
	if err != nil || !clear {
		return err
	}
	if s.testInjectBeforeFinalize != nil {
		s.testInjectBeforeFinalize(ctx, campaignID)
	}
	clear, err = s.escrowClearToFinalize(ctx, campaignID)
	if err != nil || !clear {
		return err
	}
	if _, err := s.Settler.Finalize(ctx, campaignID, 0); err != nil {
		return fmt.Errorf("poolfuzz: finalize escrow: %w", err)
	}
	return nil
}

func (s *Service) escrowClearToFinalize(ctx context.Context, campaignID string) (bool, error) {
	_ = s.reconcileCampaignNativePending(ctx, campaignID)
	// Heal applied-outbox / still-queued drift before the unpaid gate.
	if _, err := s.PromoteAppliedSettleIntents(ctx, campaignID); err != nil {
		return false, err
	}
	pending, err := s.CountPendingSettleOutbox(ctx, campaignID)
	if err != nil {
		return false, err
	}
	if pending > 0 {
		return false, nil
	}
	var unpaid int64
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items
		 WHERE campaign_id=? AND (
		   settle_run_status IN ('pending','queued','pending_floor','queued_floor')
		   OR settle_finding_status IN ('pending','queued','native_pending')
		 )`, campaignID).Scan(&unpaid); err != nil {
		return false, err
	}
	if unpaid > 0 {
		return false, nil
	}
	nativeOpen, err := s.countOpenNativeWork(ctx, campaignID)
	if err != nil {
		return false, err
	}
	return nativeOpen == 0, nil
}

// campaignAcceptsSettle gates new settle-outbox PayRun / run_floor rows.
// running|planned: always. completed|paused: allowed so in-flight CLEAN floors
// still enqueue (tryFinalizeEscrow waits for unpaid intents). cancelled: never
// (admin kill — do not create undrainable heads after origin close).
func (s *Service) campaignAcceptsSettle(ctx context.Context, id string) bool {
	if s == nil || s.DB == nil {
		return false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return false
	}
	var st string
	if err := s.DB.QueryRowContext(ctx, `SELECT status FROM fuzz_campaigns WHERE id=?`, id).Scan(&st); err != nil {
		return false
	}
	st = strings.TrimSpace(strings.ToLower(st))
	switch st {
	case "running", "planned", "completed", "paused":
		return true
	default:
		return false
	}
}

// SetCampaignStatus updates campaign lifecycle and cancels pending work when stopping.
func (s *Service) SetCampaignStatus(ctx context.Context, id, status string) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("poolfuzz: no database")
	}
	id = strings.TrimSpace(id)
	status = strings.TrimSpace(strings.ToLower(status))
	if id == "" {
		return fmt.Errorf("poolfuzz: campaign id required")
	}
	switch status {
	case "planned", "running", "paused", "completed", "cancelled":
	default:
		return fmt.Errorf("poolfuzz: invalid status %q", status)
	}
	if status == "completed" {
		_ = s.reconcileCampaignNativePending(ctx, id)
		native, nerr := s.countOpenNativeWork(ctx, id)
		if nerr != nil {
			return nerr
		}
		if native > 0 {
			return fmt.Errorf("poolfuzz: native work still open")
		}
	}
	now := time.Now().Unix()
	completedAt := int64(0)
	if status == "completed" || status == "cancelled" {
		completedAt = now
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE fuzz_campaigns
		 SET status=?, completed_at=CASE WHEN ?=0 THEN completed_at ELSE ? END
		 WHERE id=?`,
		status, completedAt, completedAt, id)
	if err != nil {
		return err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return fmt.Errorf("poolfuzz: campaign not found")
	}
	if status == "cancelled" {
		_, _ = s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items
			 SET status='cancelled', updated_at=?
			 WHERE campaign_id=? AND status IN ('pending','leased','replay_pending')`,
			now, id)
		_ = s.reconcileCampaignNativePending(ctx, id)
	} else if status == "completed" || status == "paused" {
		// Completed and paused stop new claims. A leased shard or an accepted
		// replay is already submitted work and must still finish, or the finding
		// is dropped.
		_, _ = s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items
			 SET status='cancelled', updated_at=?
			 WHERE campaign_id=? AND status='pending'`,
			now, id)
	}
	if status == "completed" || status == "cancelled" || status == "paused" {
		// Keep the rows that carry a crash signature. Everything else in this
		// queue is routine verification of a shard that did not trap, and
		// finishing it after the campaign ends buys nothing.
		//
		// A row with a worker_trap is different: it is the pending native
		// confirmation of a real crash, and it is what releases the bounty. The
		// old statement failed it along with the rest, so a short campaign could
		// find a genuine bug, record the finding, and still refund the bounty
		// because the evidence was thrown away a moment before it was read.
		// Measured on the hub: 76 rows failed this way, 2 of them carrying a
		// crash signature, both with last_error "campaign completed".
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_hunt_replay_queue
			 SET status='failed', last_error=?, verifier_id='', updated_at=?
			 WHERE campaign_id=? AND status IN ('pending','processing')
			   AND TRIM(COALESCE(worker_trap,'')) = ''`,
			"campaign "+status, now, id); err != nil &&
			!strings.Contains(strings.ToLower(err.Error()), "no such") {
			return err
		}
		// Say when confirmations are left outstanding, so a bounty that does not
		// pay has a reason somebody can read instead of a silence.
		var heldOpen int
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM fuzz_hunt_replay_queue
			  WHERE campaign_id=? AND status IN ('pending','processing')
			    AND TRIM(COALESCE(worker_trap,'')) <> ''`, id).Scan(&heldOpen); err == nil && heldOpen > 0 {
			log.Printf("poolfuzz: campaign %q went %q with %d crash verification(s) still pending — bounty settlement depends on them", id, status, heldOpen)
		}
	}
	s.invalidateSchedCache()
	return nil
}

// CancelInternalGateCampaigns stops health-check / probe pool campaigns.
func (s *Service) CancelInternalGateCampaigns(ctx context.Context, limit int) (int, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id, title, owner_ref, config_json
		 FROM fuzz_campaigns
		 WHERE status IN ('planned','running')
		   AND json_extract(config_json, '$.pool_distributed') IN (1, 'true', '1')
		 ORDER BY created_at DESC
		 LIMIT ?`, limit*4)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, title, ownerRef, cfgJSON string
		if err := rows.Scan(&id, &title, &ownerRef, &cfgJSON); err != nil {
			return n, err
		}
		cfg := parseConfigJSON(cfgJSON)
		if !IsInternalGateCampaign(id, title, ownerRef, cfg) {
			continue
		}
		if err := s.SetCampaignStatus(ctx, id, "cancelled"); err != nil {
			return n, err
		}
		n++
		if n >= limit {
			break
		}
	}
	return n, rows.Err()
}

// skipZeroProgressCancel protects paid / customer Dig-Hunt from cleanup-stale.
// Gate/bootstrap zombies without prepaid still get cancelled; prepaid escrow must
// stay open until ops finalize or workers make progress (not silent cancel).
func skipZeroProgressCancel(id, title, ownerRef, cfgJSON string) bool {
	cfg := parseConfigJSON(cfgJSON)
	if configTruthyAny(cfg, "prepaid_attested") {
		return true
	}
	if configFloatLoose(cfg, "budget_hmc") > 0 || configFloatLoose(cfg, "prepaid_attest_budget_hmc") > 0 {
		return true
	}
	huntPkg := strings.ToLower(strings.TrimSpace(jsonString(cfg["hunt_package"])))
	if huntPkg == "hunt_heavy" || huntPkg == "hunt_std" || huntPkg == "hunt_lite" || huntPkg == "hunt_msan" || huntPkg == "hunt_diff" {
		return true
	}
	digPkg := strings.ToLower(strings.TrimSpace(jsonString(cfg["dig_package"])))
	if digPkg == "scan" || digPkg == "audit" || digPkg == "deep" || digPkg == "enterprise" {
		return true
	}
	if campaignClaimTier(id, title, ownerRef) == "customer" {
		return true
	}
	return false
}

// CancelZeroProgressPoolCampaigns stops pool campaigns that never completed a run.
// Uses DB done-count (not only summary_json) so stale summaries cannot keep zombies alive.
// Skips prepaid / customer / Dig-Hunt SKU campaigns (see skipZeroProgressCancel).
func (s *Service) CancelZeroProgressPoolCampaigns(ctx context.Context, minAgeSec int64, limit int) (int, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	now := time.Now().Unix()
	if minAgeSec < 0 {
		minAgeSec = 3600
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, c.title, c.owner_ref, c.config_json, c.summary_json, c.created_at,
		        COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='done'),0) AS done_n
		 FROM fuzz_campaigns c
		 WHERE c.status IN ('planned','running')
		   AND json_extract(c.config_json, '$.pool_distributed') IN (1, 'true', '1')
		   AND (? - c.created_at) >= ?
		 ORDER BY c.created_at ASC
		 LIMIT ?`, now, minAgeSec, limit*4)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, title, ownerRef, cfgJSON, summaryJSON string
		var createdAt int64
		var doneN int
		if err := rows.Scan(&id, &title, &ownerRef, &cfgJSON, &summaryJSON, &createdAt, &doneN); err != nil {
			return n, err
		}
		_ = createdAt
		if skipZeroProgressCancel(id, title, ownerRef, cfgJSON) {
			continue
		}
		summary := parseConfigJSON(summaryJSON)
		runsDone := intFromJSON(summary["runs_done"])
		if doneN > 0 || runsDone > 0 {
			continue
		}
		if err := s.SetCampaignStatus(ctx, id, "cancelled"); err != nil {
			return n, err
		}
		n++
		if n >= limit {
			break
		}
	}
	return n, rows.Err()
}

// CancelStuckExpiredLeaseCampaigns cancels running pool campaigns whose entire queue is
// expired leases with zero done work (workers vanished; Tick would otherwise spin forever).
// Prepaid / customer Dig-Hunt are skipped — reclaim leases instead of killing paid work.
func (s *Service) CancelStuckExpiredLeaseCampaigns(ctx context.Context, minAgeSec int64, limit int) (int, error) {
	if s == nil || s.DB == nil {
		return 0, fmt.Errorf("poolfuzz: no database")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	now := time.Now().Unix()
	if minAgeSec < 60 {
		minAgeSec = 3600
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, c.title, COALESCE(c.owner_ref,''), COALESCE(c.config_json,'{}')
		 FROM fuzz_campaigns c
		 WHERE c.status='running'
		   AND json_extract(c.config_json, '$.pool_distributed') IN (1, 'true', '1')
		   AND (? - c.created_at) >= ?
		   AND COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='done'),0)=0
		   AND COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='pending'),0)=0
		   AND COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='leased'),0)>0
		   AND COALESCE((SELECT COUNT(*) FROM fuzz_work_items w WHERE w.campaign_id=c.id AND w.status='leased' AND w.lease_until>=?),0)=0
		 ORDER BY c.created_at ASC
		 LIMIT ?`, now, minAgeSec, now, limit*4)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, title, ownerRef, cfgJSON string
		if err := rows.Scan(&id, &title, &ownerRef, &cfgJSON); err != nil {
			return n, err
		}
		if skipZeroProgressCancel(id, title, ownerRef, cfgJSON) {
			continue
		}
		if err := s.SetCampaignStatus(ctx, id, "cancelled"); err != nil {
			return n, err
		}
		n++
		if n >= limit {
			break
		}
	}
	return n, rows.Err()
}

// CancelHuntCampaignsMissingHarness cancels running Hunt campaigns whose harness blob is gone.
// Workers refreshing leases would otherwise pin shards forever with zero progress.
func (s *Service) CancelHuntCampaignsMissingHarness(ctx context.Context, minAgeSec int64, limit int) (int, error) {
	if s == nil || s.DB == nil {
		return 0, fmt.Errorf("poolfuzz: no database")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	now := time.Now().Unix()
	if minAgeSec < 60 {
		minAgeSec = 900
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT c.id, c.config_json FROM fuzz_campaigns c
		 WHERE c.status IN ('planned','running')
		   AND lower(COALESCE(c.campaign_type,''))='hunt'
		   AND json_extract(c.config_json, '$.pool_distributed') IN (1, 'true', '1')
		   AND (? - c.created_at) >= ?
		 ORDER BY c.created_at ASC
		 LIMIT ?`, now, minAgeSec, limit*4)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var id, cfgJSON string
		if err := rows.Scan(&id, &cfgJSON); err != nil {
			return n, err
		}
		cfg := parseConfigJSON(cfgJSON)
		if !IsHuntCampaign(cfg) {
			continue
		}
		hash := strings.TrimSpace(jsonString(cfg["harness_hash"]))
		if hash == "" {
			continue
		}
		// Mirror the claim gate: a published harness whose content attestation disagrees with
		// the campaign config is never leased, so the campaign would sit "running" with all
		// shards pending until its time budget ends.
		if hunt.HarnessArtifactReady(ctx, s.DB, hash) == nil {
			// A lookup error (SQLITE_BUSY…) is not a mismatch: never cancel a paying campaign on it.
			if _, ferr := hunt.GetHarnessContentSHA256(ctx, s.DB, hash); ferr != nil {
				continue
			}
			if hunt.ValidContentSHA256(huntHarnessContentSHA256(ctx, s, hash, cfg)) {
				continue
			}
		}
		if err := s.SetCampaignStatus(ctx, id, "cancelled"); err != nil {
			return n, err
		}
		n++
		if n >= limit {
			break
		}
	}
	return n, rows.Err()
}

// CancelPendingOfFinishedCampaigns cancels never-claimed shards left behind when a campaign
// finishes outside SetCampaignStatus (recomputeProgress completes on the time/run budget
// without touching items), so pool stats stop counting them as pending work.
func (s *Service) CancelPendingOfFinishedCampaigns(ctx context.Context, now int64) (int64, error) {
	if s == nil || s.DB == nil {
		return 0, nil
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items SET status='cancelled', updated_at=?
		 WHERE status='pending' AND campaign_id IN (
		   SELECT id FROM fuzz_campaigns WHERE status IN ('completed','cancelled'))`, now)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.invalidateSchedCache()
	}
	return n, nil
}

// ReclaimExpiredLeases returns expired leased items to pending (Tick / health fix).
// Each reclaim bumps attempts so ForceCompleteLeaseChurnItems can break infinite
// lease→vanish→reclaim loops on the last shard of a near-done campaign.
// In-memory prove is dropped only when no crash was proved. Durable
// hunt_proven_crashes stays so a later claim, release, or near-done sweep
// cannot complete the shard as a miss.
func (s *Service) ReclaimExpiredLeases(ctx context.Context, now int64) (int64, error) {
	if s == nil || s.DB == nil {
		return 0, nil
	}
	if now <= 0 {
		now = time.Now().Unix()
	}
	rows, qerr := s.DB.QueryContext(ctx,
		`SELECT campaign_id, id, COALESCE(hunt_proven_crashes,0) FROM fuzz_work_items
		  WHERE status='leased' AND lease_until > 0 AND lease_until < ?`, now)
	if qerr == nil {
		for rows.Next() {
			var cid string
			var id int64
			var crashes int
			if rows.Scan(&cid, &id, &crashes) == nil {
				// A proved crash stays. Clearing the in-memory track here made the
				// near-done sweep complete the shard as a miss.
				if crashes <= 0 && peekLeaseProven(cid, id).CrashesOK <= 0 {
					clearLeaseProven(cid, id)
				}
			}
		}
		rows.Close()
	}
	res, err := s.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items
		 SET status='pending', lease_owner='', lease_until=0, updated_at=?,
		     attempts=attempts+1,
		     last_error=CASE
		       WHEN trim(COALESCE(last_error,''))='' THEN 'reclaimed_expired_lease'
		       WHEN last_error='reclaimed_expired_lease' THEN last_error
		       ELSE last_error
		     END
		 WHERE status='leased' AND lease_until > 0 AND lease_until < ?`,
		now, now)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		s.clearEmptyClaimCache()
	}
	return n, nil
}

// EnsureWorkItems tops up pending queue for active pool campaigns.
// Orders-publish campaigns without prepaid_attested never enqueue (Tick/sweep included).
func (s *Service) EnsureWorkItems(ctx context.Context, campaignID string, now int64) error {
	var budgetRuns int
	var status, cfgJSON string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT status, budget_runs, config_json FROM fuzz_campaigns WHERE id=? AND status IN ('planned','running')`,
		campaignID).Scan(&status, &budgetRuns, &cfgJSON); err != nil {
		return err
	}
	cfg := parseConfigJSON(cfgJSON)
	if configTruthyAny(cfg, "orders_publish") && !configTruthyAny(cfg, "prepaid_attested") {
		return nil
	}
	if escrowV2PlannedHold(status, cfg) {
		return nil
	}
	// Paid differential is coordinator-rechecked on the hub. Workers must not
	// receive shards or self-report a divergence.
	if hunt.IsDiffHunt(cfg) {
		return nil
	}
	queueDepth := 128
	if v, ok := cfg["queue_depth"]; ok {
		if n := intFromJSON(v); n > 0 && n <= 128 {
			queueDepth = n
		}
	}
	var existing int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=?`, campaignID).Scan(&existing); err != nil {
		return err
	}
	if existing >= budgetRuns {
		return nil
	}
	toCreate := budgetRuns - existing
	if toCreate > queueDepth {
		toCreate = queueDepth
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for i := 0; i < toCreate; i++ {
		inputN := uint64(existing + i + 1)
		if _, err := tx.ExecContext(ctx,
			`INSERT OR IGNORE INTO fuzz_work_items
			 (campaign_id, input_n, status, attempts, last_error, lease_owner, lease_until, result_ok, duration_ms, created_at, updated_at)
			 VALUES (?, ?, 'pending', 0, '', '', 0, 0, 0, ?, ?)`,
			campaignID, inputN, now, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if toCreate > 0 {
		s.clearEmptyClaimCache()
	}
	return nil
}

// Tick tops up queues for a rotating batch of pool campaigns (coordinator calls periodically).
// Batching EnsureWorkItems + progress avoids parking claim/submit behind full-fleet sweeps.
func (s *Service) Tick(ctx context.Context) error {
	const batch = 24
	now := time.Now().Unix()
	// Always reclaim expired leases first so vanished workers cannot pin campaigns forever.
	if _, err := s.ReclaimExpiredLeases(ctx, now); err != nil {
		return err
	}
	// Break lease-churn on every tick (cheap; only touches high-attempts / stalled leftovers).
	if _, err := s.ForceCompleteLeaseChurnItems(ctx, now, 50); err != nil {
		return err
	}
	// Every ~12 ticks (~2 min at 10s): cancel zero-progress / all-expired-lease zombies
	// and force-complete near-done campaigns stuck on the last shard (31/32 spinner).
	if s.staleSweepN.Add(1)%12 == 0 {
		if _, err := s.CancelStuckExpiredLeaseCampaigns(ctx, 3600, 50); err != nil {
			return err
		}
		if _, err := s.CancelZeroProgressPoolCampaigns(ctx, 7200, 100); err != nil {
			return err
		}
		if _, err := s.CancelHuntCampaignsMissingHarness(ctx, 900, 50); err != nil {
			return err
		}
		if _, err := s.CancelPendingOfFinishedCampaigns(ctx, now); err != nil {
			return err
		}
		if _, err := s.ForceCompleteStalledNearDoneCampaigns(ctx, now, 30); err != nil {
			return err
		}
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT id FROM fuzz_campaigns WHERE status IN ('planned','running') ORDER BY created_at ASC LIMIT 200`)
	if err != nil {
		return err
	}
	defer rows.Close()
	if _, err := s.RepairZombiePoolCampaigns(ctx, 10); err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	type campCfg struct {
		id  string
		cfg map[string]any
	}
	var pool []campCfg
	for _, id := range ids {
		var cfgJSON string
		_ = s.DB.QueryRowContext(ctx, `SELECT config_json FROM fuzz_campaigns WHERE id=?`, id).Scan(&cfgJSON)
		cfg := parseConfigJSON(cfgJSON)
		if !poolDistributed(cfg) {
			continue
		}
		pool = append(pool, campCfg{id: id, cfg: cfg})
	}
	if len(pool) == 0 {
		if pins, err := fuzznative.LoadPins(""); err == nil {
			_, _ = fuzznative.ReclaimStuckRunning(ctx, s.DB, 3600, 200)
			_, _ = fuzznative.ProcessPending(ctx, s.DB, pins, 5)
		}
		_ = s.reconcileNativePendingStamps(ctx)
		_ = s.flushDeferredBounties(ctx)
		_ = s.reconcileNativePendingStamps(ctx)
		return nil
	}
	start := 0
	n := batch
	if len(pool) <= batch {
		n = len(pool)
	} else {
		start = int(s.tickRR.Add(1) % uint64(len(pool)))
	}
	for i := 0; i < n; i++ {
		c := pool[(start+i)%len(pool)]
		if err := s.EnsureWorkItems(ctx, c.id, now); err != nil {
			return err
		}
		if err := s.reconcileActiveCampaignWork(ctx, c.id, now); err != nil {
			return err
		}
		if _, err := s.recomputeProgress(ctx, c.id, now); err != nil {
			return err
		}
	}
	if pins, err := fuzznative.LoadPins(""); err == nil {
		_, _ = fuzznative.ReclaimStuckRunning(ctx, s.DB, 3600, 200)
		_, _ = fuzznative.ProcessPending(ctx, s.DB, pins, 5)
	}
	_ = s.reconcileNativePendingStamps(ctx)
	_ = s.flushDeferredBounties(ctx)
	_ = s.reconcileNativePendingStamps(ctx)
	return nil
}

const claimCandidateLimit = 512 // retained for tests / callers; claim path is campaign-RR now

// Claim leases one work item for a pool worker.
// Phases (index-friendly, no global FIFO over huge pending walls):
//  1. customer campaigns (full sweep — always before bootstrap)
//  2. near-complete (throttled every 32nd claim)
//  3. expired lease reclaim
//  4. round-robin among other + bootstrap
func (s *Service) Claim(ctx context.Context, workerID string, now int64) (ClaimedWork, bool, error) {
	return s.ClaimWithOptions(ctx, workerID, now, ClaimOptions{})
}

// ClaimOptions narrows Claim to work the worker can actually execute.
type ClaimOptions struct {
	// SkipHunt: the worker cannot run Hunt ASAN harnesses. Hunt campaigns are skipped at
	// selection time instead of leased, released and re-leased: customer Hunt campaigns
	// sit in phase 1, so a dig-only worker used to get the same Hunt shard back on every
	// try and never reached dig/bootstrap work while any Hunt campaign had pending rows.
	SkipHunt bool
}

// ClaimWithOptions is Claim with worker-capability filtering (see ClaimOptions).
func (s *Service) ClaimWithOptions(ctx context.Context, workerID string, now int64, opts ClaimOptions) (ClaimedWork, bool, error) {
	var out ClaimedWork
	workerID = strings.TrimSpace(workerID)
	if workerID == "" {
		return out, false, fmt.Errorf("poolfuzz: worker_id required")
	}
	s.emptyClaimMu.Lock()
	if time.Now().Before(s.emptyClaimUntil) {
		s.emptyClaimMu.Unlock()
		return out, false, nil
	}
	s.emptyClaimMu.Unlock()

	customers, rest, err := s.runnablePoolCampaignIDsByTier(ctx, now)
	if err != nil {
		return out, false, err
	}

	// Skip campaigns with no pending rows (one DISTINCT probe beats N empty UPDATEs).
	customers = s.filterIDsWithPendingWork(ctx, customers)
	restPending := s.filterIDsWithPendingWork(ctx, rest)

	// Phase 1: customer pending always wins over bootstrap lease reclaim / RR.
	// Round-robin within the customer tier so an older heavy Hunt cannot starve
	// later prepaid campaigns (FIFO-by-created_at left every claim on the first
	// unfinished customer id while 12k pending remained).
	if len(customers) > 0 {
		// Round-robin owners, then campaigns of that owner. Counting campaign
		// rows let one tenant split a minimum budget into many ids and take the
		// customer-tier claim share.
		owners, byOwner := s.customerOwnerGroups(customers)
		if len(owners) == 0 {
			owners = customers
		}
		start := int(s.claimRR.Add(1) % uint64(len(owners)))
		for i := 0; i < len(owners); i++ {
			owner := owners[(start+i)%len(owners)]
			camps := byOwner[owner]
			if len(camps) == 0 {
				camps = []string{owner}
			}
			campStart := 0
			if len(camps) > 0 {
				campStart = int(s.claimRR.Load() % uint64(len(camps)))
			}
			for j := 0; j < len(camps); j++ {
				cid := camps[(campStart+j)%len(camps)]
				if work, ok, err := s.claimOnePendingInCampaignOpts(ctx, workerID, cid, now, opts); err != nil || ok {
					return work, ok, err
				}
			}
		}
	}

	// Phase 2: near-complete — throttle (every 32nd claim) to avoid SQLite lock storms.
	if s.claimRR.Load()%32 == 0 {
		nearIDs, nerr := s.nearCompleteCampaignIDs(ctx)
		if nerr == nil && len(nearIDs) > 0 && len(nearIDs) <= 8 {
			nearIDs = s.filterIDsWithPendingWork(ctx, nearIDs)
			for _, cid := range nearIDs {
				if work, ok, err := s.claimOnePendingInCampaignOpts(ctx, workerID, cid, now, opts); err != nil || ok {
					return work, ok, err
				}
			}
		}
	}

	// Phase 3: reclaim expired leases (only when no customer pending above).
	{
		// SkipHunt workers look deeper: expired Hunt leases at the head must not hide an
		// expired dig lease behind them.
		expLimit := 16
		if opts.SkipHunt {
			expLimit = 128
		}
		rows, err := s.DB.QueryContext(ctx, `
			SELECT id, campaign_id, input_n, COALESCE(hunt_proven_crashes,0) FROM fuzz_work_items
			 WHERE status='leased' AND lease_until < ?
			 ORDER BY lease_until ASC LIMIT ?`, now, expLimit)
		if err != nil {
			return out, false, err
		}
		type exp struct {
			id, inputN uint64
			camp       string
			crashes    int
		}
		var expired []exp
		for rows.Next() {
			var e exp
			var id int64
			if err := rows.Scan(&id, &e.camp, &e.inputN, &e.crashes); err != nil {
				rows.Close()
				return out, false, err
			}
			e.id = uint64(id)
			expired = append(expired, e)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return out, false, err
		}
		for _, e := range expired {
			var title, ownerRef, cfgJSON string
			if err := s.DB.QueryRowContext(ctx,
				`SELECT title, COALESCE(owner_ref,''), config_json FROM fuzz_campaigns WHERE id=? AND status IN ('planned','running')`,
				e.camp).Scan(&title, &ownerRef, &cfgJSON); err != nil {
				continue
			}
			cfg := parseConfigJSON(cfgJSON)
			if !poolDistributed(cfg) || IsInternalGateCampaign(e.camp, title, ownerRef, cfg) {
				continue
			}
			if opts.SkipHunt && IsHuntCampaign(cfg) {
				continue
			}
			leaseSec := leaseSecondsForConfig(cfg)
			// A new lease starts with zero prove — seeds, edges AND crashes. The
			// crash FINDING is honored out of band (recorded in fuzz_findings when
			// proven, paid to its finder by the deferred-bounty flush), so it must
			// not ride the work item into a successor's shard PayRun. Keeping it let
			// the next worker on the row collect a full PayRun for a predecessor's
			// crash (audit). Force-complete still reads a crash kept on a row that
			// stays pending; only a re-lease to a new worker clears it.
			res, err := s.DB.ExecContext(ctx,
				`UPDATE fuzz_work_items SET status='leased', lease_owner=?, lease_until=?, updated_at=?,
				     hunt_proven_seeds=0, hunt_proven_edges=0, hunt_proven_crashes=0,
				     hunt_proven_engine='', hunt_proven_engine_ver=''
				 WHERE id=? AND campaign_id=? AND status='leased' AND lease_until < ?`,
				workerID, now+leaseSec, now, int64(e.id), e.camp, now)
			if err != nil {
				return out, false, err
			}
			aff, _ := res.RowsAffected()
			if aff == 0 {
				continue
			}
			clearLeaseProven(e.camp, int64(e.id))
			s.clearEmptyClaimCache()
			work, err := s.buildClaimedWork(ctx, e.camp, int64(e.id), e.inputN, cfg, workerID)
			if err != nil {
				return out, false, err
			}
			s.stampClaimedHuntEngine(ctx, e.camp, int64(e.id), workerID, work.HuntEngine)
			return work, true, nil
		}
	}

	// Phase 4: RR among other + bootstrap (pending-filtered).
	// A filtered (capability-limited) miss says nothing about work for other workers, so it
	// must not arm the global empty-claim cache.
	if len(restPending) == 0 {
		if !opts.SkipHunt {
			s.noteEmptyClaim()
		}
		return out, false, nil
	}
	start := int(s.claimRR.Add(1) % uint64(len(restPending)))
	for i := 0; i < len(restPending); i++ {
		cid := restPending[(start+i)%len(restPending)]
		if work, ok, err := s.claimOnePendingInCampaignOpts(ctx, workerID, cid, now, opts); err != nil || ok {
			if ok {
				s.clearEmptyClaimCache()
			}
			return work, ok, err
		}
	}
	if !opts.SkipHunt {
		s.noteEmptyClaim()
	}
	return out, false, nil
}

// emptyClaimNegativeCacheTTL is how long Claim returns empty without re-scanning SQLite.
// Default 400ms keeps idle fleets responsive; raise via HACKME_POOL_EMPTY_CLAIM_MS (50–5000).
func emptyClaimNegativeCacheTTL() time.Duration {
	d := 400 * time.Millisecond
	if v := strings.TrimSpace(os.Getenv("HACKME_POOL_EMPTY_CLAIM_MS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 50 && n <= 5000 {
			d = time.Duration(n) * time.Millisecond
		}
	}
	return d
}

func (s *Service) noteEmptyClaim() {
	s.emptyClaimMu.Lock()
	s.emptyClaimUntil = time.Now().Add(emptyClaimNegativeCacheTTL())
	s.emptyClaimMu.Unlock()
}

// filterIDsWithPendingWork drops campaign IDs that have no pending work items.
// Fail-open (return ids unchanged) on query error so claim still works.
func (s *Service) filterIDsWithPendingWork(ctx context.Context, ids []string) []string {
	if s == nil || s.DB == nil || len(ids) == 0 {
		return ids
	}
	const chunk = 64
	have := make(map[string]struct{}, len(ids))
	for i := 0; i < len(ids); i += chunk {
		end := i + chunk
		if end > len(ids) {
			end = len(ids)
		}
		part := ids[i:end]
		args := make([]any, len(part))
		ph := make([]string, len(part))
		for j, id := range part {
			args[j] = id
			ph[j] = "?"
		}
		q := `SELECT DISTINCT campaign_id FROM fuzz_work_items
		       WHERE status='pending' AND COALESCE(last_error,'') <> 'lease_churn_held' AND campaign_id IN (` + strings.Join(ph, ",") + `)`
		rows, err := s.DB.QueryContext(ctx, q, args...)
		if err != nil {
			return ids
		}
		for rows.Next() {
			var cid string
			if rows.Scan(&cid) == nil {
				have[cid] = struct{}{}
			}
		}
		rows.Close()
	}
	out := make([]string, 0, len(have))
	for _, id := range ids {
		if _, ok := have[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

func (s *Service) clearEmptyClaimCache() {
	s.emptyClaimMu.Lock()
	s.emptyClaimUntil = time.Time{}
	s.emptyClaimMu.Unlock()
}

// ReleaseWorkLease returns a leased item to pending (auth reject / worker give-up).
// released is false when no matching lease was held (caller should treat as failure).
func (s *Service) ReleaseWorkLease(ctx context.Context, campaignID string, itemID int64, workerID string) (released bool, err error) {
	campaignID = strings.TrimSpace(campaignID)
	workerID = strings.TrimSpace(workerID)
	if campaignID == "" || itemID <= 0 || workerID == "" {
		return false, fmt.Errorf("poolfuzz: release lease requires campaign_id, item_id, worker_id")
	}
	now := time.Now().Unix()
	var crashes int
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(hunt_proven_crashes,0) FROM fuzz_work_items
		  WHERE id=? AND campaign_id=? AND status='leased' AND lease_owner=?`,
		itemID, campaignID, workerID).Scan(&crashes)
	res, err := s.DB.ExecContext(ctx, `
		UPDATE fuzz_work_items
		   SET status='pending', lease_owner='', lease_until=0, updated_at=?,
		       hunt_proven_seeds=0, hunt_proven_edges=0,
		       hunt_proven_engine='', hunt_proven_engine_ver=''
		 WHERE id=? AND campaign_id=? AND status='leased' AND lease_owner=?`,
		now, itemID, campaignID, workerID)
	if err != nil {
		return false, err
	}
	aff, _ := res.RowsAffected()
	if aff > 0 {
		if crashes <= 0 && peekLeaseProven(campaignID, itemID).CrashesOK <= 0 {
			clearLeaseProven(campaignID, itemID)
		}
		s.clearEmptyClaimCache()
		return true, nil
	}
	return false, nil
}

// claimOnePendingInCampaign leases the oldest pending row in one campaign.
// Uses a single atomic UPDATE…WHERE id=(SELECT…) so empty campaigns do not
// pay BEGIN IMMEDIATE (that stampeded claim latency under no_fuzz_work).
func (s *Service) claimOnePendingInCampaign(ctx context.Context, workerID, campaignID string, now int64) (ClaimedWork, bool, error) {
	return s.claimOnePendingInCampaignOpts(ctx, workerID, campaignID, now, ClaimOptions{})
}

func (s *Service) claimOnePendingInCampaignOpts(ctx context.Context, workerID, campaignID string, now int64, opts ClaimOptions) (ClaimedWork, bool, error) {
	var out ClaimedWork
	var title, ownerRef, cfgJSON string
	var status string
	err := s.DB.QueryRowContext(ctx, `
		SELECT title, COALESCE(owner_ref,''), status, config_json
		  FROM fuzz_campaigns
		 WHERE id=? AND status IN ('planned','running')`, campaignID).Scan(&title, &ownerRef, &status, &cfgJSON)
	if err == sql.ErrNoRows {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	cfg := parseConfigJSON(cfgJSON)
	if !poolDistributed(cfg) || IsInternalGateCampaign(campaignID, title, ownerRef, cfg) {
		return out, false, nil
	}
	if escrowV2PlannedHold(status, cfg) {
		return out, false, nil
	}
	if opts.SkipHunt && IsHuntCampaign(cfg) {
		return out, false, nil
	}
	// Hunt: never lease shards when the ASAN harness is missing — workers would only spin leases.
	// Report #34: also require a bindable content attestation (config must not disagree with
	// published bytes) before leasing, so a poisoned campaign cannot error-starve the fleet.
	if IsHuntCampaign(cfg) {
		if huntMSANPoolClaimBlocked(cfg) {
			// MSAN pool scheduling is off. Do not lease ASAN shards for an MSAN campaign.
			return out, false, nil
		}
		hash := strings.TrimSpace(jsonString(cfg["harness_hash"]))
		if hash == "" || hunt.HarnessArtifactReady(ctx, s.DB, hash) != nil {
			return out, false, nil
		}
		if !hunt.ValidContentSHA256(huntHarnessContentSHA256(ctx, s, hash, cfg)) {
			return out, false, nil
		}
	}
	leaseSec := leaseSecondsForConfig(cfg)
	// RETURNING the updated row. Looking up "latest leased id for this worker"
	// handed back a different shard whenever the same worker already held a lease
	// touched in the same second, and the real lease then sat until reclaim.
	var itemID int64
	var inputN uint64
	err = s.DB.QueryRowContext(ctx, `
		UPDATE fuzz_work_items
		   SET status='leased', lease_owner=?, lease_until=?, updated_at=?,
		       hunt_proven_seeds=0, hunt_proven_edges=0, hunt_proven_crashes=0,
		       hunt_proven_engine='', hunt_proven_engine_ver=''
		 WHERE id = (
		   SELECT id FROM fuzz_work_items
		    WHERE campaign_id=? AND status='pending'
		      AND COALESCE(last_error,'') <> 'lease_churn_held'
		    ORDER BY updated_at ASC, id ASC LIMIT 1
		 )
		   AND campaign_id=? AND status='pending'
		   AND COALESCE(last_error,'') <> 'lease_churn_held'
		 RETURNING id, input_n`,
		workerID, now+leaseSec, now, campaignID, campaignID).Scan(&itemID, &inputN)
	if err == sql.ErrNoRows {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	// Drop any in-memory prove track from the previous owner so this fresh lease
	// cannot inherit a predecessor's crash into its shard PayRun (the DB columns
	// were already zeroed in the claim UPDATE above).
	clearLeaseProven(campaignID, itemID)
	s.clearEmptyClaimCache()
	work, err := s.buildClaimedWork(ctx, campaignID, itemID, inputN, cfg, workerID)
	if err != nil {
		_, _ = s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items
			 SET status='pending', lease_owner='', lease_until=0, updated_at=?
			 WHERE id=? AND campaign_id=? AND status='leased' AND lease_owner=?`,
			now, itemID, campaignID, workerID)
		return out, false, err
	}
	s.stampClaimedHuntEngine(ctx, campaignID, itemID, workerID, work.HuntEngine)
	return work, true, nil
}

// runnablePoolCampaignIDs lists running/planned pool campaigns (no EXISTS scan — claim probes each).
func (s *Service) runnablePoolCampaignIDs(ctx context.Context, now int64) ([]string, error) {
	customers, rest, err := s.runnablePoolCampaignIDsByTier(ctx, now)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(customers)+len(rest))
	out = append(out, customers...)
	out = append(out, rest...)
	return out, nil
}

// runnablePoolCampaignIDsByTier splits customer vs other+bootstrap for strict order priority.
// Results are cached briefly to avoid re-parsing every campaign config_json on each claim.
func (s *Service) runnablePoolCampaignIDsByTier(ctx context.Context, now int64) (customers, rest []string, err error) {
	const ttl = 750 * time.Millisecond
	s.schedMu.Lock()
	if time.Since(s.schedCachedAt) < ttl && s.schedCachedAt.Unix() > 0 {
		customers = append([]string(nil), s.schedCustomers...)
		rest = append([]string(nil), s.schedRest...)
		s.schedMu.Unlock()
		return customers, rest, nil
	}
	s.schedMu.Unlock()

	_ = now
	rows, err := s.DB.QueryContext(ctx, `
		SELECT c.id, c.title, COALESCE(c.owner_ref,''), c.status, c.config_json
		  FROM fuzz_campaigns c
		 WHERE c.status IN ('planned','running')
		   AND lower(c.id) NOT LIKE '%probe%'
		   AND lower(c.id) NOT LIKE 'pool-sync-gate%'
		   AND lower(c.id) NOT LIKE 'pool-sync-node-%'
		   AND lower(c.id) NOT LIKE 'campaign-gate-%'
		   AND lower(c.id) NOT LIKE 'campaign-diag%'
		 ORDER BY c.created_at ASC`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	type row struct {
		id, title, owner, status, cfg string
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.title, &r.owner, &r.status, &r.cfg); err != nil {
			return nil, nil, err
		}
		cfg := parseConfigJSON(r.cfg)
		if !poolDistributed(cfg) || IsInternalGateCampaign(r.id, r.title, r.owner, cfg) {
			continue
		}
		if escrowV2PlannedHold(r.status, cfg) {
			continue
		}
		all = append(all, r)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	var other, bootstrap []string
	for _, r := range all {
		switch campaignClaimTier(r.id, r.title, r.owner) {
		case "customer":
			customers = append(customers, r.id)
		case "bootstrap":
			bootstrap = append(bootstrap, r.id)
		default:
			other = append(other, r.id)
		}
	}
	rest = append(rest, other...)
	rest = append(rest, bootstrap...)

	owners := make(map[string]string, len(customers))
	for _, r := range all {
		if campaignClaimTier(r.id, r.title, r.owner) == "customer" {
			owners[r.id] = strings.TrimSpace(r.owner)
		}
	}
	s.schedMu.Lock()
	s.schedCustomers = append([]string(nil), customers...)
	s.schedOwners = owners
	s.schedRest = append([]string(nil), rest...)
	s.schedCachedAt = time.Now()
	s.schedMu.Unlock()
	return customers, rest, nil
}

func (s *Service) customerOwnerGroups(customers []string) ([]string, map[string][]string) {
	s.schedMu.Lock()
	owners := s.schedOwners
	s.schedMu.Unlock()
	byOwner := map[string][]string{}
	var order []string
	seen := map[string]bool{}
	for _, id := range customers {
		owner := ""
		if owners != nil {
			owner = owners[id]
		}
		if owner == "" {
			owner = id
		}
		if !seen[owner] {
			seen[owner] = true
			order = append(order, owner)
		}
		byOwner[owner] = append(byOwner[owner], id)
	}
	return order, byOwner
}

func campaignClaimTier(id, title, ownerRef string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	title = strings.ToLower(strings.TrimSpace(title))
	owner := strings.ToLower(strings.TrimSpace(ownerRef))
	// Prepaid / B2B customer owners beat bootstrap-in-id naming. Otherwise Dig/Hunt
	// campaigns named campaign-bootstrap-* stay in the bootstrap tier forever and are
	// starved by any customer Hunt backlog (Phase 1 never drains).
	if strings.HasPrefix(id, "hunt-customer-") ||
		strings.Contains(title, "customer hunt") ||
		strings.HasPrefix(owner, "customer:") ||
		strings.HasPrefix(owner, "hmc-") {
		return "customer"
	}
	if owner != "" &&
		!strings.HasPrefix(owner, "qa:") &&
		!strings.HasPrefix(owner, "e2e:") &&
		!strings.HasPrefix(owner, "fleet:") &&
		!strings.HasPrefix(owner, "diag:") &&
		!strings.HasPrefix(owner, "test:") &&
		!strings.HasPrefix(owner, "matrix:") &&
		!strings.HasPrefix(owner, "founder:") &&
		!strings.HasPrefix(owner, "bootstrap:") {
		return "customer"
	}
	if strings.Contains(id, "bootstrap") || strings.Contains(title, "bootstrap") || strings.HasPrefix(owner, "bootstrap:") {
		return "bootstrap"
	}
	return "other"
}

// nearCompleteCampaignIDsFast — only campaigns already near done (cheap budget compare via summary).
func (s *Service) nearCompleteCampaignIDs(ctx context.Context) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `
		SELECT c.id, c.budget_runs, COALESCE(c.summary_json,'{}')
		  FROM fuzz_campaigns c
		 WHERE c.status IN ('planned','running')
		   AND c.budget_runs > 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id, sum string
		var budget int
		if err := rows.Scan(&id, &budget, &sum); err != nil {
			return nil, err
		}
		done := 0
		var m map[string]any
		if json.Unmarshal([]byte(sum), &m) == nil {
			switch v := m["runs_done"].(type) {
			case float64:
				done = int(v)
			case int:
				done = v
			}
		}
		if budget > 0 && done >= budget-32 {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// Submit records a completed fuzz work item from a pool worker.
func (s *Service) Submit(ctx context.Context, req SubmitRequest) error {
	_, err := s.SubmitWithOutcome(ctx, req)
	return err
}

// SubmitWithOutcome records pool work and returns async replay metadata when Hunt verify is queued.
func (s *Service) SubmitWithOutcome(ctx context.Context, req SubmitRequest) (SubmitOutcome, error) {
	now := time.Now().Unix()
	workerID := strings.TrimSpace(req.WorkerID)
	if workerID == "" {
		return SubmitOutcome{}, fmt.Errorf("poolfuzz: worker_id required")
	}
	req.WorkerID = workerID
	lease, err := s.loadWorkLeaseState(ctx, req.CampaignID, req.ItemID)
	if err != nil {
		return SubmitOutcome{}, err
	}
	retrySubmit := false
	if lease.Status == "leased" {
		if err := requireActiveSubmitLease(lease, workerID, now); err != nil {
			return SubmitOutcome{}, err
		}
	} else if submitRetryAllowed(lease) {
		retrySubmit = true
	} else {
		return SubmitOutcome{}, requireActiveSubmitLease(lease, workerID, now)
	}
	// Test hook: expire the lease after the start check and before eval/complete.
	if submitEvalHook != nil {
		submitEvalHook()
	}

	cfgJSON := ""
	_ = s.DB.QueryRowContext(ctx, `SELECT config_json FROM fuzz_campaigns WHERE id=?`, req.CampaignID).Scan(&cfgJSON)
	cfg := parseConfigJSON(cfgJSON)
	isHunt := IsHuntCampaign(cfg)
	if isHunt {
		if err := s.bindHuntSubmitEngine(ctx, cfg, &req); err != nil {
			return SubmitOutcome{}, err
		}
	}
	// Dig claim ships TrimSeedByteCorpusForWire; trim coordinator cfg before
	// segment/hygiene prove so byteAnchorBase matches the worker (Qodo/jokeez High).
	if !isHunt {
		applySeedByteCorpusWireTrim(cfg)
	}
	sem := fuzzengine.ParseCheckSemantics(cfg)
	hasWasm := !isHunt && wasmHexFromConfig(cfg) != ""

	inputN := lease.InputN
	expectedU, expectedB, err := s.expectedInputsForSubmit(ctx, req.CampaignID, req.ItemID, inputN, cfg)
	if err != nil {
		return SubmitOutcome{}, err
	}
	if req.InputN != 0 && req.InputN != inputN {
		return SubmitOutcome{}, fmt.Errorf("poolfuzz: input_n mismatch")
	}
	if req.ActualInput != expectedU {
		return SubmitOutcome{}, fmt.Errorf("poolfuzz: actual_input mismatch")
	}
	if len(expectedB) > 0 {
		if len(req.InputBytes) != len(expectedB) || !bytes.Equal(req.InputBytes, expectedB) {
			return SubmitOutcome{}, fmt.Errorf("poolfuzz: input_bytes mismatch")
		}
	} else if len(req.InputBytes) > 0 {
		return SubmitOutcome{}, fmt.Errorf("poolfuzz: unexpected input_bytes")
	}
	maxB := fuzzengine.ParseMaxInputBytes(cfg)
	if isHunt {
		maxB = hunt.HuntMaxInputBytes(cfg)
	}
	if len(expectedB) > maxB {
		return SubmitOutcome{}, fmt.Errorf("poolfuzz: input_bytes exceed max_input_bytes")
	}
	execPer := PoolExecPerUnit(cfg)
	if isHunt {
		execPer = huntSubmitExecExpected(cfg, req)
	}
	if execPer > 1 {
		if req.SegmentExecDone != execPer {
			return SubmitOutcome{}, fmt.Errorf("poolfuzz: segment_exec_done mismatch want %d got %d", execPer, req.SegmentExecDone)
		}
	} else if req.SegmentExecDone > 0 && req.SegmentExecDone != 1 {
		return SubmitOutcome{}, fmt.Errorf("poolfuzz: unexpected segment_exec_done for single-exec unit")
	}
	if retrySubmit && !(isHunt && !huntEngineSubmitMode(req) && huntReplayAsyncEnabled() && poolDistributed(cfg)) {
		if lease.Status != "done" || !retryMinerMatches(lease, req.MinerAddress) {
			if lease.Status == "cancelled" {
				return SubmitOutcome{ReplayStatus: huntReplayStatusDone}, nil
			}
			if lease.Status == workStatusReplayPending {
				return SubmitOutcome{Async: true, ReplayStatus: huntReplayStatusPending}, nil
			}
			return SubmitOutcome{ReplayStatus: huntReplayStatusDone}, nil
		}
	}
	var seeds []fuzzengine.PoolCorpusSeed
	if (!isHunt && (fuzzengine.GuidedSchedulingEnabled(cfg) || execPer > 1)) || (isHunt && hunt.HuntCorpusGuided(cfg)) {
		var err error
		seeds, err = s.SeedsForWorkItem(ctx, req.CampaignID, req.ItemID, cfg)
		if err != nil {
			return SubmitOutcome{}, err
		}
	}
	var checkResult int32
	var trap string
	var pass bool
	var recordFinding bool
	var findingU uint64
	var findingB []byte
	var huntOrigLen int
	var seg fuzzengine.SegmentResult
	if isHunt {
		engineMode := huntEngineSubmitMode(req)
		if engineMode {
			serverWallMS, errWall := s.huntEngineServerWallMS(ctx, req.CampaignID, req.ItemID, req.WorkerID, now)
			if errWall != nil {
				return SubmitOutcome{}, errWall
			}
			if err := checkHuntEngineWallFloor(req, cfg, serverWallMS); err != nil {
				return SubmitOutcome{}, err
			}
		}
		// Coverage engine CLEAN/crash: sync verify (no L1 async mutator replay).
		if !engineMode && huntReplayAsyncEnabled() && poolDistributed(cfg) {
			// A CLEAN canary must be rejected before the async queue. The replay
			// worker never saw the sync miss check, so a miss could be marked done.
			if req.CheckResult == 0 && strings.TrimSpace(req.Trap) == "" {
				if err := s.rejectCanaryMissIfNeeded(ctx, cfg, req, expectedU, expectedB); err != nil {
					return SubmitOutcome{}, err
				}
			}
			out, err := s.enqueueHuntReplay(ctx, req, inputN)
			return out, err
		}
		var err error
		var huntFindingB []byte
		checkResult, trap, pass, recordFinding, huntFindingB, huntOrigLen, err = s.evalHuntSubmitCheck(ctx, req.CampaignID, inputN, cfg, req, expectedB, seeds)
		if err != nil {
			return SubmitOutcome{}, err
		}
		findingU = expectedU
		findingB = expectedB
		if recordFinding && len(huntFindingB) > 0 {
			findingB = huntFindingB
			findingU = fuzzengine.PackInputBytesToU64(findingB)
		}
		req.InputN = inputN
		req.ActualInput = expectedU
		req.InputBytes = expectedB
		req.CheckResult = checkResult
		req.Trap = trap
		if engineMode {
			proven := s.takeLeaseProvenPersist(ctx, req.CampaignID, req.ItemID)
			// Stamp worker engine/version + proven counters for customer reports (audit).
			s.stampHuntProvenOnSubmit(ctx, req.CampaignID, req.ItemID, req.WorkerID, proven, req.HuntEngine, req.EngineVersion)
			// Coordinator-proven edges/crashes only — ignore miner edges_touched.
			// floor_only campaigns (pool-attach / non–afl-cc) never unlock full pay via edges.
			kind, fullPay := DecideHuntEnginePayForConfig(cfg, proven.ProvenEdges, proven.SeedsAccepted, proven.CrashesOK, req.EdgesTouched, req.EdgesTouchedOK)
			if recordFinding {
				kind, fullPay = HuntEnginePayCrash, true
			}
			// Canary: CLEAN without crash claim after known-crash seed → reject.
			if pass && !recordFinding {
				if err := s.rejectCanaryMissIfNeeded(ctx, cfg, req, expectedU, expectedB); err != nil {
					return SubmitOutcome{}, err
				}
			}
			noteHuntEnginePay(kind, fullPay)
			now = time.Now().Unix()
			if err := s.finalizeHuntSubmit(ctx, finalizeHuntSubmitParams{
				req: req, cfg: cfg, inputN: inputN, expectedU: expectedU, expectedB: expectedB,
				pass: pass, recordFinding: recordFinding, findingU: findingU, findingB: findingB,
				huntOrigLen: huntOrigLen, fromReplayPending: false, now: now,
				enginePayKind: kind, engineFullPay: fullPay, engineMode: true,
			}); err != nil {
				return SubmitOutcome{}, err
			}
			return SubmitOutcome{ReplayStatus: huntReplayStatusDone}, nil
		}
		if pass && !recordFinding {
			if err := s.rejectCanaryMissIfNeeded(ctx, cfg, req, expectedU, expectedB); err != nil {
				return SubmitOutcome{}, err
			}
		}
		// Non-engine Hunt submits must still honor hunt_edge_pay=floor_only —
		// otherwise CLEAN shards enqueue full PayRun and drain the runs pool 10× faster.
		var legacyKind string
		var legacyFull bool
		legacyEngineGate := false
		if huntEdgePayFloorOnly(cfg) {
			legacyEngineGate = true
			if recordFinding {
				legacyKind, legacyFull = HuntEnginePayCrash, true
			} else {
				legacyKind, legacyFull = HuntEnginePayFloor, false
			}
			noteHuntEnginePay(legacyKind, legacyFull)
		}
		now = time.Now().Unix()
		if err := s.finalizeHuntSubmit(ctx, finalizeHuntSubmitParams{
			req: req, cfg: cfg, inputN: inputN, expectedU: expectedU, expectedB: expectedB,
			pass: pass, recordFinding: recordFinding, findingU: findingU, findingB: findingB,
			huntOrigLen: huntOrigLen, fromReplayPending: false, now: now,
			enginePayKind: legacyKind, engineFullPay: legacyFull, engineMode: legacyEngineGate,
		}); err != nil {
			return SubmitOutcome{}, err
		}
		return SubmitOutcome{ReplayStatus: huntReplayStatusDone}, nil
	}
	dec := decidePoolReplay(cfg, sem, req, execPer)
	digReplayStatus := dec.Reason
	if !dec.Full {
		// Clean Dig hygiene: no full segment replay, but NEVER trust miner check_result
		// alone for pass/PayRun — prove locked input with coordinator WASM (C1).
		if err := checkCleanHygieneFloor(req, execPer, cfg); err != nil {
			return SubmitOutcome{}, err
		}
		if err := s.rejectCanaryMissIfNeeded(ctx, cfg, req, expectedU, expectedB); err != nil {
			return SubmitOutcome{}, err
		}
		minerPass, _ := fuzzengine.EvalCheck(sem, req.CheckResult, nil)
		if !minerPass {
			return SubmitOutcome{}, fmt.Errorf("poolfuzz: hygiene_skip requires CLEAN check_result")
		}
		if hygieneProveEnabled() {
			if hygieneSegmentProveApplies(cfg, execPer) {
				var proveErr error
				// Discard trap/finding payloads from prove — CLEAN hygiene path resets them.
				checkResult, _, pass, recordFinding, _, _, seg, proveErr = s.evalSubmitCheck(ctx, cfg, sem, inputN, expectedU, expectedB, seeds)
				if proveErr != nil {
					return SubmitOutcome{}, proveErr
				}
				if hasWasm && execPer > 1 && seg.ExecDone != seg.ExecExpected {
					return SubmitOutcome{}, fmt.Errorf("poolfuzz: incomplete hygiene segment prove %d/%d", seg.ExecDone, seg.ExecExpected)
				}
				if recordFinding || !pass {
					return SubmitOutcome{}, fmt.Errorf("poolfuzz: hygiene_segment_not_clean: coordinator segment prove rejected CLEAN claim")
				}
				trap = ""
				recordFinding = false
				findingU = expectedU
				findingB = expectedB
				digReplayStatus = replayReasonHygieneSegment
			} else {
				var proveErr error
				checkResult, _, pass, recordFinding, proveErr = s.proveHygieneAnchorCheck(ctx, cfg, sem, expectedU, expectedB)
				if proveErr != nil {
					return SubmitOutcome{}, proveErr
				}
				if recordFinding || !pass {
					return SubmitOutcome{}, fmt.Errorf("poolfuzz: hygiene_anchor_not_clean: coordinator prove rejected CLEAN claim")
				}
				trap = ""
				recordFinding = false
				findingU = expectedU
				findingB = expectedB
			}
		} else {
			pass = minerPass
			checkResult = req.CheckResult
			trap = ""
			recordFinding = false
			findingU = expectedU
			findingB = expectedB
		}
	} else {
		var err error
		checkResult, trap, pass, recordFinding, findingU, findingB, seg, err = s.evalSubmitCheck(ctx, cfg, sem, inputN, expectedU, expectedB, seeds)
		if err != nil {
			return SubmitOutcome{}, err
		}
		if hasWasm && execPer > 1 && seg.ExecDone != seg.ExecExpected {
			return SubmitOutcome{}, fmt.Errorf("poolfuzz: incomplete segment replay %d/%d", seg.ExecDone, seg.ExecExpected)
		}
		// Canary on sample/full path: CLEAN after full replay still means miss.
		if pass && !recordFinding {
			if err := s.rejectCanaryMissIfNeeded(ctx, cfg, req, expectedU, expectedB); err != nil {
				return SubmitOutcome{}, err
			}
		}
	}
	req.InputN = inputN
	req.ActualInput = expectedU
	req.InputBytes = expectedB
	req.CheckResult = checkResult
	req.Trap = trap

	miner := strings.TrimSpace(req.MinerAddress)
	// Report #26: bind miner for pass OR confirmed finding (bounty needs address).
	// Never bind on rejected checks (fake_crash: pass=false, recordFinding=false).
	minerBind := ""
	if pass || recordFinding {
		minerBind = miner
	}
	// Run-pay when CLEAN, or Dig soft findings (detector/property) that bound a miner.
	// fake_crash keeps recordFinding=false → no PayRun. Hunt stays pass-only (coverage CLEAN).
	wantRunSettle := s.Settler != nil && escrowEnabled(cfg) && minerBind != "" &&
		(pass || (!IsHuntCampaign(cfg) && recordFinding))
	if wantRunSettle && !s.campaignAcceptsSettle(ctx, req.CampaignID) {
		wantRunSettle = false
	}
	runSettleStatus := ""
	if wantRunSettle {
		runSettleStatus = "pending"
	}
	wantAnySettle := s.Settler != nil && escrowEnabled(cfg) && minerBind != ""
	if workerID == "" {
		return SubmitOutcome{}, fmt.Errorf("poolfuzz: worker_id required")
	}
	// Completing UPDATE must use the clock at finish, not the frozen start timestamp.
	now = time.Now().Unix()
	var outcome SubmitOutcome
	err = s.withCampaignSettle(req.CampaignID, func() error {
		// H03: only the active lease owner may complete work (no pending/empty-owner harvest).
		res, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items
		 SET status='done', attempts=attempts+1, result_ok=?, duration_ms=?, last_error=?, lease_owner='', lease_until=0, updated_at=?,
		     miner_address=?,
		     settle_run_status=CASE WHEN ?!='' THEN ? ELSE settle_run_status END
		 WHERE id=? AND campaign_id=?
		   AND status='leased'
		   AND lease_owner=?
		   AND lease_until>=?`,
			boolToInt(pass), req.DurationMS, sealedWorkNote(cfg, req.Trap), now,
			minerBind, runSettleStatus, runSettleStatus,
			req.ItemID, req.CampaignID, workerID, now)
		if err != nil {
			return err
		}
		aff, _ := res.RowsAffected()
		if aff == 0 {
			var st, owner string
			var leaseUntil int64
			_ = s.DB.QueryRowContext(ctx,
				`SELECT status, COALESCE(lease_owner,''), COALESCE(lease_until,0) FROM fuzz_work_items WHERE id=? AND campaign_id=?`,
				req.ItemID, req.CampaignID).Scan(&st, &owner, &leaseUntil)
			switch st {
			case "pending":
				return fmt.Errorf("poolfuzz: work item not leased (claim first)")
			case "leased":
				if owner != "" && owner != workerID {
					return fmt.Errorf("poolfuzz: work item leased by another worker")
				}
				if owner == workerID && leaseUntil < time.Now().Unix() {
					return fmt.Errorf("poolfuzz: work item lease expired")
				}
				return fmt.Errorf("poolfuzz: work item not leased by worker")
			case "done":
				// A previous attempt may have marked the shard done and then failed
				// to insert the finding. Retry that insert bound to the original
				// work-item miner. A later submitter must not mint a finding.
				if recordFinding {
					orig, lerr := s.loadWorkLeaseState(ctx, req.CampaignID, req.ItemID)
					if lerr != nil {
						return lerr
					}
					if retryMinerMatches(orig, req.MinerAddress) {
						submitReq := req
						submitReq.MinerAddress = orig.Miner
						submitReq.ActualInput = findingU
						if len(findingB) > 0 {
							submitReq.InputBytes = findingB
						} else {
							submitReq.InputBytes = expectedB
						}
						skip, serr := s.crashFindingAlreadyKnown(ctx, req.CampaignID, submitReq, cfg)
						if serr != nil {
							return serr
						}
						if !skip {
							if _, _, _, ierr := s.insertFinding(ctx, submitReq, cfg, sem, hasWasm, now); ierr != nil {
								return ierr
							}
						}
					}
				}
			case "cancelled":
				// Already finished — still flush unsettled payment intents (PayRun may have failed earlier).
			default:
				if st == "" {
					return fmt.Errorf("poolfuzz: work item not found")
				}
			}
			if err := s.flushPendingSettles(ctx, req.CampaignID, req.ItemID, cfg); err != nil {
				return err
			}
			completed, err := s.recomputeProgress(ctx, req.CampaignID, now)
			if err != nil {
				return err
			}
			if completed && s.Settler != nil && escrowEnabled(cfg) {
				if err := s.tryFinalizeEscrowLocked(ctx, req.CampaignID); err != nil {
					return err
				}
			}
			return nil
		}
		ftHint := ""
		if recordFinding {
			if IsHuntCampaign(cfg) {
				ft, _, _ := classifyHuntFinding(cfg, req)
				ftHint = ft
			} else if fuzzengine.IsHangTrap(req.Trap) {
				ftHint = "timeout_hang"
			} else if strings.TrimSpace(req.Trap) != "" {
				ft, _, _ := fuzzengine.ClassifyWasmTrap(req.ActualInput, req.Trap, true)
				ftHint = ft
			}
		}
		var findingSeverity string
		var findingType string
		var findingID string
		// Novel crash-class findings only (exact bytes OR StableCrashBucket). Same invariant
		// as AcceptResearchCorpusDelta — Dig submit must not re-mint finding/bounty/bonus
		// for a crash-preserving mutant (valax sibling on the non-corpus_delta path).
		// Check before corpus writes: observe and a later-exec row both set is_crash,
		// and campaignCrashInputKnown treats that row as already recorded.
		novelFinding := recordFinding
		submitReq := req
		if novelFinding {
			submitReq.ActualInput = findingU
			if len(findingB) > 0 {
				submitReq.InputBytes = findingB
			} else {
				submitReq.InputBytes = expectedB
			}
			if skip, serr := s.crashFindingAlreadyKnown(ctx, req.CampaignID, submitReq, cfg); serr != nil {
				return serr
			} else if skip {
				novelFinding = false
			}
		}
		// Insert before corpus crash writes. A later-exec observe and the anchor
		// observe both set is_crash, and a failed insert must still retry.
		if novelFinding {
			var err error
			findingID, findingSeverity, findingType, err = s.insertFinding(ctx, submitReq, cfg, sem, hasWasm, now)
			if err != nil {
				return err
			}
		}
		var newEdge, newPath bool
		var covErr error
		if len(seg.ExecCoverage) > 0 {
			newEdge, newPath, covErr = s.recordSegmentCoverage(ctx, req.CampaignID, inputN, cfg, seeds, seg, now, ftHint)
		} else {
			newEdge, newPath, covErr = s.recordCoverage(ctx, req.CampaignID, cfg, req.ActualInput, req.InputBytes, nil, now)
		}
		if covErr != nil {
			return covErr
		}
		// A fault on exec 2+ belongs to that input. The locked claim bytes stay
		// the pay anchor and only pick up a finding when exec 0 itself faulted.
		anchorFinding := recordFinding && segmentAnchorReceivesFinding(seg)
		if err := s.observePoolCorpusNovelty(ctx, req.CampaignID, req.ActualInput, req.InputBytes, anchorFinding, now, true, newEdge, newPath, ftHint); err != nil {
			return err
		}
		if wantAnySettle {
			if novelFinding && huntBountyEligible(cfg, findingSeverity) && s.bountyAllowed(ctx, cfg, findingID) {
				_, _ = s.DB.ExecContext(ctx,
					`UPDATE fuzz_work_items SET settle_finding_status='pending', settle_finding_severity=? WHERE id=? AND campaign_id=?`,
					findingSeverity, req.ItemID, req.CampaignID)
			} else if novelFinding && huntBountyEligible(cfg, findingSeverity) && fuzzengine.BountyRequiresNative(cfg) {
				_, _ = s.DB.ExecContext(ctx,
					`UPDATE fuzz_work_items SET settle_finding_status='native_pending', settle_finding_severity=? WHERE id=? AND campaign_id=? AND settle_finding_status=''`,
					findingSeverity, req.ItemID, req.CampaignID)
			}
			if err := s.flushPendingSettles(ctx, req.CampaignID, req.ItemID, cfg); err != nil {
				return err
			}
			// One-shot unique-crash micro-bonus (does not close the confirmed-native bounty).
			// Crash-class only — detector/property noise must not skim the bonus pool.
			// workItemID=0 so outbox dedupes campaign-wide (first crash wins).
			canaryHit, canaryErr := s.workItemIsCanary(ctx, req.CampaignID, req.ItemID)
			if canaryErr != nil {
				return canaryErr
			}
			if novelFinding && !canaryHit && miner != "" && fuzzengine.IsCrashClass(findingType) {
				if _, err := s.Settler.PayCrashBonus(ctx, req.CampaignID, miner, 0, 0); err != nil {
					// already paid / depleted / closed are non-fatal for the submit path
					low := strings.ToLower(err.Error())
					if !strings.Contains(low, "already paid") && !strings.Contains(low, "depleted") && !strings.Contains(low, "closed") {
						return fmt.Errorf("poolfuzz: settle crash bonus: %w", err)
					}
				}
			}
		}
		completed, err := s.recomputeProgress(ctx, req.CampaignID, now)
		if err != nil {
			return err
		}
		if completed && s.Settler != nil && escrowEnabled(cfg) {
			if err := s.tryFinalizeEscrowLocked(ctx, req.CampaignID); err != nil {
				return err
			}
		}
		outcome = SubmitOutcome{ReplayStatus: digReplayStatus}
		return nil
	})
	if err != nil {
		return SubmitOutcome{}, err
	}
	return outcome, nil
}

// flushPendingSettles pays unsettled run/finding intents exactly once (idempotent status transitions).
// Local status stays queued until origin ACK / durable applied confirmation — never mark paid on enqueue-only.
func (s *Service) flushPendingSettles(ctx context.Context, campaignID string, itemID int64, cfg map[string]any) error {
	if s == nil || s.DB == nil || s.Settler == nil || !escrowEnabled(cfg) {
		return nil
	}
	var miner, runSt, findSt, findSev string
	var runOutbox, findOutbox int64
	err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(miner_address,''), COALESCE(settle_run_status,''), COALESCE(settle_finding_status,''), COALESCE(settle_finding_severity,''),
		        COALESCE(settle_run_outbox_id,0), COALESCE(settle_finding_outbox_id,0)
		 FROM fuzz_work_items WHERE campaign_id=? AND id=?`, campaignID, itemID).Scan(&miner, &runSt, &findSt, &findSev, &runOutbox, &findOutbox)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	miner = strings.TrimSpace(miner)
	if miner == "" {
		return nil
	}
	runSt = strings.TrimSpace(strings.ToLower(runSt))
	findSt = strings.TrimSpace(strings.ToLower(findSt))
	if runSt == "pending" || runSt == "queued" || runSt == "pending_floor" || runSt == "queued_floor" {
		var res SettleResult
		var err error
		floor := runSt == "pending_floor" || runSt == "queued_floor"
		if floor {
			res, err = s.Settler.PayRunFloor(ctx, campaignID, miner, itemID, runOutbox)
		} else {
			res, err = s.Settler.PayRun(ctx, campaignID, miner, itemID, runOutbox)
		}
		if err != nil {
			return fmt.Errorf("poolfuzz: settle run: %w", err)
		}
		next := "queued"
		if floor {
			next = "queued_floor"
		}
		if res.Applied {
			next = "paid"
		}
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items SET settle_run_status=?, settle_run_outbox_id=?
			 WHERE campaign_id=? AND id=? AND settle_run_status IN ('pending','queued','pending_floor','queued_floor')`,
			next, res.OutboxID, campaignID, itemID); err != nil {
			return err
		}
	}
	if findSt == "pending" || findSt == "queued" {
		sev := strings.TrimSpace(findSev)
		canary, canaryErr := s.workItemIsCanary(ctx, campaignID, itemID)
		if canaryErr != nil {
			return canaryErr
		}
		if canary {
			// An honest canary hit proves the worker ran the seed. It is not a
			// customer finding and must not mint PayFinding.
			if _, err := s.DB.ExecContext(ctx,
				`UPDATE fuzz_work_items SET settle_finding_status='paid' WHERE campaign_id=? AND id=? AND settle_finding_status IN ('pending','queued')`,
				campaignID, itemID); err != nil {
				return err
			}
		} else if huntBountyEligible(cfg, sev) {
			res, err := s.Settler.PayFinding(ctx, campaignID, miner, sev, itemID, findOutbox)
			if err != nil {
				return fmt.Errorf("poolfuzz: settle finding: %w", err)
			}
			next := "queued"
			if res.Applied {
				next = "paid"
			}
			if _, err := s.DB.ExecContext(ctx,
				`UPDATE fuzz_work_items SET settle_finding_status=?, settle_finding_outbox_id=?
				 WHERE campaign_id=? AND id=? AND settle_finding_status IN ('pending','queued')`,
				next, res.OutboxID, campaignID, itemID); err != nil {
				return err
			}
		} else if _, err := s.DB.ExecContext(ctx,
			`UPDATE fuzz_work_items SET settle_finding_status='paid' WHERE campaign_id=? AND id=? AND settle_finding_status IN ('pending','queued')`,
			campaignID, itemID); err != nil {
			return err
		}
	}
	return nil
}

func bountySeverity(sev string) bool {
	switch strings.TrimSpace(strings.ToLower(sev)) {
	case "medium", "high", "critical":
		return true
	default:
		return false
	}
}

func (s *Service) evalSubmitCheck(ctx context.Context, cfg map[string]any, sem fuzzengine.CheckSemantics, inputN, inputU uint64, inputB []byte, seeds []fuzzengine.PoolCorpusSeed) (checkResult int32, trap string, pass bool, recordFinding bool, findingU uint64, findingB []byte, seg fuzzengine.SegmentResult, err error) {
	wasmHex := wasmHexFromConfig(cfg)
	if wasmHex == "" {
		// H9: escrow Dig campaigns must not auto-pass without a verifier.
		if escrowEnabled(cfg) && !IsHuntCampaign(cfg) {
			return 0, "", false, false, 0, nil, seg, fmt.Errorf("poolfuzz: escrow campaign requires wasm_check_hex")
		}
		return 0, "", true, false, inputU, inputB, seg, nil
	}
	wasm, err := hex.DecodeString(wasmHex)
	if err != nil || len(wasm) == 0 {
		return 0, "", false, false, 0, nil, seg, fmt.Errorf("poolfuzz: invalid campaign wasm")
	}
	if vErr := sandbox.ValidateCheckWasm(ctx, wasm); vErr != nil {
		return 0, "", false, false, 0, nil, seg, fmt.Errorf("poolfuzz: invalid campaign wasm: %w", vErr)
	}
	timeoutMS := sandbox.Policy().CheckTimeoutMS
	if timeoutMS <= 0 {
		timeoutMS = 5000
	}
	var sess *sandbox.CheckSession
	runOne := func(runCtx context.Context, inU uint64, inB []byte) (int32, string, error, []byte) {
		inB = fuzzengine.ClampInputBytes(inB, cfg)
		if sess != nil {
			var out sandbox.CheckOutcome
			var execErr error
			if len(inB) > 0 {
				out, execErr = sess.OutcomeInput(runCtx, inB)
			} else {
				out, execErr = sess.Outcome(runCtx, inU)
			}
			if execErr != nil {
				return 0, execErr.Error(), execErr, nil
			}
			return out.CheckI32(), "", nil, out.EdgeBitmap
		}
		if len(inB) > 0 {
			out, execErr := sandbox.InvokeCheckOutcomeInput(runCtx, wasm, inB)
			if execErr != nil {
				return 0, execErr.Error(), execErr, nil
			}
			return out.CheckI32(), "", nil, out.EdgeBitmap
		}
		out, execErr := sandbox.InvokeCheckOutcome(runCtx, wasm, inU)
		if execErr != nil {
			return 0, execErr.Error(), execErr, nil
		}
		return out.CheckI32(), "", nil, out.EdgeBitmap
	}
	replayCfg := poolReplayConfig(cfg)
	execPer := PoolExecPerUnit(cfg)
	if execPer <= 1 {
		runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
		defer cancel()
		checkResult, trap, execErr, edgeBitmap := runOne(runCtx, inputU, inputB)
		if execErr != nil {
			pass, recordFinding = fuzzengine.EvalCheck(sem, 0, execErr)
			return 0, trap, pass, recordFinding, inputU, inputB, seg, nil
		}
		pass, recordFinding = fuzzengine.EvalCheck(sem, checkResult, nil)
		edge, path := fuzzengine.CoverageBucketsForExec(cfg, inputU, inputB, edgeBitmap)
		seg.ExecCoverage = []fuzzengine.CoverageSample{{Edge: edge, Path: path}}
		if recordFinding {
			return checkResult, trap, pass, true, inputU, inputB, seg, nil
		}
		return checkResult, trap, pass, false, inputU, inputB, seg, nil
	}
	segCtx, cancel := context.WithTimeout(ctx, time.Duration(int(timeoutMS)*execPer)*time.Millisecond)
	defer cancel()
	sess, err = sandbox.OpenCheckSession(segCtx, wasm)
	if err != nil {
		return 0, "", false, false, inputU, inputB, seg, err
	}
	sess.SetPerCall(time.Duration(timeoutMS) * time.Millisecond)
	defer sess.Close()
	seg = fuzzengine.EvalSegment(segCtx, inputN, replayCfg, seeds, sem, runOne)
	findingU = inputU
	findingB = inputB
	if seg.RecordFinding {
		findingU = seg.FindingInputU
		findingB = seg.FindingInputB
	}
	return seg.CheckResult, seg.Trap, seg.Pass, seg.RecordFinding, findingU, findingB, seg, nil
}

// segmentAnchorReceivesFinding reports whether the locked claim input is the
// exec that faulted. A later exec keeps the finding; exec 0 stays the pay anchor.
func segmentAnchorReceivesFinding(seg fuzzengine.SegmentResult) bool {
	if !seg.RecordFinding {
		return true
	}
	return seg.FindingExec <= 0
}

// recordSegmentCoverage marks each exec's buckets seen. Returned flags are only
// the claim anchor (exec 0). A later exec that added an edge, or that faulted,
// is stored as its own corpus row. That novelty and any crash/hang are not
// credited to the anchor. Miner edges_touched is not consulted.
func (s *Service) recordSegmentCoverage(ctx context.Context, campaignID string, inputN uint64, cfg map[string]any, seeds []fuzzengine.PoolCorpusSeed, seg fuzzengine.SegmentResult, now int64, findingHint string) (newEdge, newPath bool, err error) {
	replayCfg := poolReplayConfig(cfg)
	storeLater := func(execIdx int, inU uint64, inB []byte, e, p bool) error {
		fault := seg.RecordFinding && execIdx == seg.FindingExec && execIdx > 0
		if !e && !p && !fault {
			return nil
		}
		if fault && (len(seg.FindingInputB) > 0 || seg.FindingInputU != 0) {
			inU = seg.FindingInputU
			inB = append([]byte(nil), seg.FindingInputB...)
		}
		hint := ""
		if fault {
			hint = findingHint
		}
		return s.observePoolCorpusNovelty(ctx, campaignID, inU, inB, fault, now, true, e, p, hint)
	}
	if len(seg.ExecCoverage) > 0 {
		for i, c := range seg.ExecCoverage {
			e, p, err := s.recordCoverageBuckets(ctx, campaignID, c.Edge, c.Path, now)
			if err != nil {
				return false, false, err
			}
			if i == 0 {
				newEdge, newPath = e, p
				continue
			}
			inU, inB := fuzzengine.SegmentExecInput(inputN, uint64(i), replayCfg, seeds)
			if err := storeLater(i, inU, inB, e, p); err != nil {
				return false, false, err
			}
		}
		return newEdge, newPath, nil
	}
	execPer := fuzzengine.ExecPerUnit(replayCfg)
	for execIdx := uint64(0); execIdx < uint64(execPer); execIdx++ {
		inU, inB := fuzzengine.SegmentExecInput(inputN, execIdx, replayCfg, seeds)
		edge, path := fuzzengine.CoverageBucketsForExec(replayCfg, inU, inB, nil)
		e, p, err := s.recordCoverageBuckets(ctx, campaignID, edge, path, now)
		if err != nil {
			return false, false, err
		}
		if execIdx == 0 {
			newEdge, newPath = e, p
			continue
		}
		if err := storeLater(int(execIdx), inU, inB, e, p); err != nil {
			return false, false, err
		}
	}
	return newEdge, newPath, nil
}

func (s *Service) recordCoverageBuckets(ctx context.Context, campaignID string, edge, path int, now int64) (newEdge, newPath bool, err error) {
	newEdge, err = s.coverageBucketNew(ctx, campaignID, "edge", edge, now)
	if err != nil {
		return false, false, err
	}
	newPath, err = s.coverageBucketNew(ctx, campaignID, "path", path, now)
	if err != nil {
		return false, false, err
	}
	return newEdge, newPath, nil
}

func (s *Service) recordCoverage(ctx context.Context, campaignID string, cfg map[string]any, input uint64, inputBytes []byte, edgeBitmap []byte, now int64) (newEdge, newPath bool, err error) {
	edge, path := fuzzengine.CoverageBucketsForExec(cfg, input, inputBytes, edgeBitmap)
	return s.recordCoverageBuckets(ctx, campaignID, edge, path, now)
}

// ExecuteLocally runs sandbox check on coordinator (used by tests); workers normally submit results.
func ExecuteLocally(ctx context.Context, wasmHex string, input uint64, timeoutMS int) (checkResult int32, durationMS int, trap string, err error) {
	start := time.Now()
	wasm, err := hex.DecodeString(strings.TrimSpace(wasmHex))
	if err != nil || len(wasm) == 0 {
		return 0, 0, "", fmt.Errorf("invalid wasm")
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()
	ok, execErr := sandbox.InvokeCheck(runCtx, wasm, input)
	durationMS = int(time.Since(start).Milliseconds())
	if execErr != nil {
		return 0, durationMS, execErr.Error(), nil
	}
	if ok {
		return 1, durationMS, "", nil
	}
	return 0, durationMS, "", nil
}

// ExecuteLocallyBytes runs sandbox check with byte input (P4 pool tests).
func ExecuteLocallyBytes(ctx context.Context, wasmHex string, input []byte, timeoutMS int) (checkResult int32, durationMS int, trap string, err error) {
	start := time.Now()
	wasm, err := hex.DecodeString(strings.TrimSpace(wasmHex))
	if err != nil || len(wasm) == 0 {
		return 0, 0, "", fmt.Errorf("invalid wasm")
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()
	ok, execErr := sandbox.InvokeCheckInput(runCtx, wasm, input)
	durationMS = int(time.Since(start).Milliseconds())
	if execErr != nil {
		return 0, durationMS, execErr.Error(), nil
	}
	if ok {
		return 1, durationMS, "", nil
	}
	return 0, durationMS, "", nil
}

func (s *Service) bountyAllowed(ctx context.Context, cfg map[string]any, findingID string) bool {
	if !fuzzengine.BountyRequiresNative(cfg) {
		return true
	}
	if findingID == "" || s.DB == nil {
		return false
	}
	ok, err := fuzznative.IsFindingNativeEligibleForBounty(ctx, s.DB, findingID)
	return err == nil && ok
}

// crashFindingAlreadyKnown reports whether this sanitizer/crash trap was already recorded
// for the campaign (exact bytes or StableCrashBucket). Empty trap → not a crash novelty gate.
// sealedWorkNote is what a work row may store. The sanitizer text stays in the
// customer box, not in last_error.
func sealedWorkNote(cfg map[string]any, trap string) string {
	if fuzzreport.Pub(cfg) == nil {
		return strings.TrimSpace(trap)
	}
	if strings.TrimSpace(trap) == "" {
		return ""
	}
	return "sealed"
}

func (s *Service) crashFindingAlreadyKnown(ctx context.Context, campaignID string, req SubmitRequest, cfg map[string]any) (bool, error) {
	trap := strings.TrimSpace(req.Trap)
	if trap == "" {
		return false, nil
	}
	u := req.ActualInput
	sha := ""
	if len(req.InputBytes) > 0 {
		u = fuzzengine.PackInputBytesToU64(req.InputBytes)
		sha = fuzzengine.InputBytesSHA256(req.InputBytes)
	}
	if fuzzreport.Pub(cfg) != nil && sha != "" {
		sha = fuzzreport.InputFingerprint(campaignID, sha)
	}
	if known, err := s.campaignCrashInputKnown(ctx, campaignID, u, sha); err != nil {
		return false, err
	} else if known {
		return true, nil
	}
	bucket := fuzzengine.StableCrashBucket("native_crash", trap)
	if known, err := s.campaignCrashBucketKnown(ctx, campaignID, bucket); err != nil {
		return false, err
	} else if known {
		return true, nil
	}
	return false, nil
}

func (s *Service) insertFinding(ctx context.Context, req SubmitRequest, cfg map[string]any, sem fuzzengine.CheckSemantics, hasWasm bool, now int64) (findingID, severity, findingType string, err error) {
	inputBytes := req.InputBytes
	var inputSHA string
	var artifactPath string
	var repro string
	sealPub := fuzzreport.Pub(cfg)
	if len(inputBytes) > 0 {
		inputSHA = fuzzengine.InputBytesSHA256(inputBytes)
		if sealPub == nil {
			artifactPath = fuzzartifacts.WriteInputBytes(req.CampaignID, inputSHA, inputBytes)
			if IsHuntCampaign(cfg) {
				repro = fuzzupstream.ReproCmdHuntNative(inputBytes)
			} else {
				wasmHex := wasmHexFromConfig(cfg)
				wasmPath := fuzzartifacts.WriteWasmHex(req.CampaignID, wasmHex)
				repro = fuzzengine.ReproCmdBytes(wasmPath, inputBytes)
			}
		}
	} else {
		inputSHA = fuzzengine.InputSHA256(req.ActualInput)
		if sealPub == nil {
			wasmHex := wasmHexFromConfig(cfg)
			wasmPath := fuzzartifacts.WriteWasmHex(req.CampaignID, wasmHex)
			artifactPath = fuzzartifacts.WriteInput(req.CampaignID, inputSHA, req.ActualInput)
			repro = fuzzengine.ReproCmdTool(wasmPath, req.ActualInput)
		}
	}
	rawSHA := inputSHA
	if sealPub != nil {
		inputSHA = fuzzreport.InputFingerprint(req.CampaignID, rawSHA)
	}
	ft, sev, title := fuzzengine.ClassifyCheckFail(req.ActualInput, hasWasm, sem)
	if IsHuntCampaign(cfg) {
		ft, sev, title = classifyHuntFinding(cfg, req)
	} else if sem == fuzzengine.SemanticsInvariant {
		// Rechecked coordinator result only. Worker check_result is overwritten
		// before insertFinding; timeout/malformed return fail-closes.
		ft, sev, title = fuzzengine.ClassifyInvariant(req.ActualInput, req.CheckResult, req.Trap)
	} else if strings.TrimSpace(req.Trap) != "" {
		ft, sev, title = fuzzengine.ClassifyWasmTrap(req.ActualInput, req.Trap, hasWasm)
	}
	if len(inputBytes) > 0 && sem == fuzzengine.SemanticsDetector && strings.TrimSpace(req.Trap) == "" {
		title = fuzzengine.BytesDetectorTitle(inputBytes)
	}
	if !IsHuntCampaign(cfg) && sem != fuzzengine.SemanticsInvariant {
		ft, sev = fuzzengine.CustomerGuardFinding(cfg, ft, sev)
	}
	findingType = ft
	severity = sev
	findingID = fmt.Sprintf("finding-pool-%s-%d-%d", req.CampaignID, req.ItemID, now)
	op, itemID, qty := fuzzengine.WasmCheckInputParts(req.ActualInput)
	if sealPub == nil {
		_ = fuzzartifacts.WriteWasmHex(req.CampaignID, wasmHexFromConfig(cfg))
	}
	triage := fuzzengine.ClassifyFinding(ft, sev)
	detailMap := map[string]any{
		"source":          "pool_fuzz_worker_v2",
		"worker_id":       req.WorkerID,
		"miner_address":   strings.TrimSpace(req.MinerAddress),
		"input_n":         req.InputN,
		"actual_input":    req.ActualInput,
		"input_mode":      fuzzengine.ParseInputMode(cfg),
		"input_len":       len(inputBytes),
		"check_result":    req.CheckResult,
		"op_type":         op,
		"item_id":         itemID, // WasmCheckInputParts field, not the pool work-item id
		"work_item_id":    req.ItemID,
		"quantity":        qty,
		"trap":            req.Trap,
		"check_semantics": string(sem),
		"triage_class":    triage.Class,
		"triage_label":    triage.Label,
		"zero_day_hint":   triage.ZeroDayHint,
	}
	var crashDedup string
	if trap := strings.TrimSpace(req.Trap); trap != "" {
		if key := fuzzengine.StableCrashBucket(ft, trap); key != "" && key != "crash|generic" {
			if sealPub != nil {
				crashDedup = fuzzreport.BucketToken(req.CampaignID, key)
			} else {
				detailMap["stable_crash_key"] = key
			}
		}
	}
	if isCanary, canaryErr := s.workItemIsCanary(ctx, req.CampaignID, req.ItemID); canaryErr != nil {
		return "", "", "", fmt.Errorf("poolfuzz: canary lookup: %w", canaryErr)
	} else if isCanary {
		detailMap["is_canary"] = true
		detailMap["source"] = "pool_fuzz_canary_v1"
	}
	if IsHuntCampaign(cfg) {
		if info, ok := fuzzupstream.ParseHuntTrap(strings.TrimSpace(req.Trap)); ok {
			detailMap["sanitizer_class"] = info.Class
			detailMap["sanitizer_subtype"] = info.Subtype
			detailMap["sanitizer_label"] = info.Label
		}
	}
	if len(inputBytes) > 0 {
		detailMap["input_hex"] = hex.EncodeToString(inputBytes)
		detailMap["input_len"] = len(inputBytes)
		if IsHuntCampaign(cfg) {
			detailMap["repro_kind"] = "hunt_native"
			origLen := req.InputOriginalLen
			if origLen <= 0 {
				origLen = len(inputBytes)
			}
			if origLen > len(inputBytes) {
				detailMap["input_hex_original_len"] = origLen
				detailMap["hunt_trimmed"] = true
			}
		}
		if gp := strings.TrimSpace(jsonString(cfg["guard_pack"])); gp != "" {
			detailMap["guard_pack"] = gp
			preview := string(inputBytes)
			detailMap["explain"] = fuzzingcli.ExplainPackFinding(gp, preview, title)
		}
	} else if gp := strings.TrimSpace(jsonString(cfg["guard_pack"])); gp != "" {
		detailMap["guard_pack"] = gp
		detailMap["explain"] = fuzzingcli.ExplainPackFinding(gp, title, title)
	}
	storedTitle := title
	detail, _ := json.Marshal(detailMap)
	if sealPub != nil {
		detailMap["title"] = title
		detailMap["input_sha256"] = rawSHA
		env, eerr := fuzzreport.Envelope(sealPub, detailMap, crashDedup)
		if eerr != nil {
			return "", "", "", eerr
		}
		detail = []byte(env)
		storedTitle = "sealed"
		artifactPath = ""
		repro = ""
	}
	_, err = s.DB.ExecContext(ctx,
		`INSERT OR IGNORE INTO fuzz_findings
		 (id, campaign_id, finding_type, severity, title, input_sha256, artifact_path, repro_cmd, detail_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		findingID, req.CampaignID, ft, sev, storedTitle, inputSHA, artifactPath, repro, string(detail), now)
	if err != nil {
		return "", "", "", err
	}
	_, _ = s.DB.ExecContext(ctx,
		`INSERT INTO fuzz_corpus (campaign_id, input_sha256, first_seen_at, last_seen_at, hits, last_finding_id, artifact_path)
		 VALUES (?, ?, ?, ?, 1, ?, ?)
		 ON CONFLICT(campaign_id, input_sha256) DO UPDATE SET
		   last_seen_at=excluded.last_seen_at,
		   hits=fuzz_corpus.hits+1,
		   last_finding_id=excluded.last_finding_id,
		   artifact_path=CASE WHEN excluded.artifact_path<>'' THEN excluded.artifact_path ELSE fuzz_corpus.artifact_path END`,
		req.CampaignID, inputSHA, now, now, findingID, artifactPath)
	if fuzzengine.NativeReproEnabled(cfg) {
		guard := strings.TrimSpace(jsonString(cfg["guard_name"]))
		if guard == "" {
			guard = strings.TrimSpace(jsonString(cfg["upstream_guard"]))
		}
		upstream := fuzzengine.UpstreamTarget(cfg)
		if IsHuntCampaign(cfg) {
			upstream = strings.TrimSpace(jsonString(cfg["upstream_target_id"]))
			if guard == "" {
				guard = upstream
			}
		}
		ib := inputBytes
		if sealPub != nil {
			ib = nil
			upstream = ""
			guard = ""
		} else if len(ib) == 0 {
			ib = make([]byte, 8)
			for i := 0; i < 8; i++ {
				ib[i] = byte(req.ActualInput >> (8 * i))
			}
		}
		if IsHuntCampaign(cfg) && ft == "native_crash" {
			_ = fuzznative.QueueJobVerified(ctx, s.DB, findingID, req.CampaignID, inputSHA, ib, upstream, guard, fuzznative.StatusNativeCrash, now)
		} else {
			_ = fuzznative.QueueJob(ctx, s.DB, findingID, req.CampaignID, inputSHA, ib, upstream, guard, now)
		}
	}
	return findingID, severity, findingType, nil
}

// countLivePoolWork is leased shards plus accepted Hunt submissions waiting on replay.
// Close and complete must treat both as live: replay_pending is already submitted.
func (s *Service) countLivePoolWork(ctx context.Context, campaignID string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status IN ('leased','replay_pending')`,
		campaignID).Scan(&n)
	return n, err
}

// countOpenNativeWork is native repro still queued or running, plus shards whose
// finding is stamped native_pending. A campaign must not complete, and escrow
// must not close, while that work is open.
// Completed, cancelled, and failed campaigns ignore leftover pending/running
// queue rows. Those rows can remain after native processing is paused, and they
// must not inflate progress native_pending or block escrow finalize. Stamps
// still count: a live native_pending stamp is unpaid finding work.
func (s *Service) countOpenNativeWork(ctx context.Context, campaignID string) (int, error) {
	var queued, stamped int
	var campStatus string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COALESCE(status,'') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&campStatus); err != nil && err != sql.ErrNoRows {
		return 0, err
	}
	if !campaignNativeQueueTerminal(campStatus) {
		if err := s.DB.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM fuzz_native_queue WHERE campaign_id=? AND status IN ('pending','running')`,
			campaignID).Scan(&queued); err != nil {
			return 0, err
		}
	}
	if err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND settle_finding_status='native_pending'`,
		campaignID).Scan(&stamped); err != nil {
		return 0, err
	}
	return queued + stamped, nil
}

func campaignNativeQueueTerminal(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "cancelled", "failed":
		return true
	default:
		return false
	}
}

func (s *Service) recomputeProgress(ctx context.Context, campaignID string, now int64) (completed bool, err error) {
	var done, crashed, sumDuration int
	if err := s.DB.QueryRowContext(ctx,
		`SELECT
		   COALESCE(SUM(CASE WHEN status='done' THEN 1 ELSE 0 END),0),
		   COALESCE(SUM(CASE WHEN status='done' AND result_ok=0 THEN 1 ELSE 0 END),0),
		   COALESCE(SUM(CASE WHEN status='done' THEN duration_ms ELSE 0 END),0)
		 FROM fuzz_work_items WHERE campaign_id=?`, campaignID).Scan(&done, &crashed, &sumDuration); err != nil {
		return false, err
	}
	var edges, paths int
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_coverage_seen WHERE campaign_id=? AND kind='edge'`, campaignID).Scan(&edges)
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_coverage_seen WHERE campaign_id=? AND kind='path'`, campaignID).Scan(&paths)
	var budgetRuns, budgetSeconds int
	var startedAt int64
	var status, summaryJSON, cfgJSON string
	if err := s.DB.QueryRowContext(ctx,
		`SELECT budget_runs, budget_seconds, started_at, status, summary_json, config_json FROM fuzz_campaigns WHERE id=?`,
		campaignID).Scan(&budgetRuns, &budgetSeconds, &startedAt, &status, &summaryJSON, &cfgJSON); err != nil {
		return false, err
	}
	cfg := parseConfigJSON(cfgJSON)
	summary := parseConfigJSON(summaryJSON)
	summary["fuzz_engine"] = fuzzengine.MetaFromConfig(cfg)
	summary["runs_done"] = done
	summary["new_edges"] = edges
	summary["new_paths"] = paths
	// failed_checks = work items with result_ok=0 (includes detector rejects).
	// unique_crashes = crash-class findings only (honest customer metric).
	summary["failed_checks"] = crashed
	crashClass, _ := s.countCrashClassFindings(ctx, campaignID)
	summary["unique_crashes"] = crashClass
	summary["crash_count"] = crashClass
	stallEdges := edges
	if IsHuntCampaign(cfg) && HuntEngineEnabled() && hunt.IsCoverageEngine(hunt.HuntEngineFromConfig(cfg)) {
		var proven int
		_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_coverage_seen WHERE campaign_id=? AND kind='proven_edge'`, campaignID).Scan(&proven)
		stallEdges = proven
		summary["coverage_proven_edges"] = proven
		if jsonString(summary["coverage_stall_metric"]) != "proven_edge" {
			summary["coverage_stall_metric"] = "proven_edge"
			summary["coverage_edges_peak"] = proven
			summary["coverage_gain_runs"] = done
			summary["coverage_gain_crashes"] = crashClass
		}
	}
	summary["heartbeat_at"] = now
	summary["pool_workers"] = true
	if done > 0 {
		summary["avg_duration_ms"] = sumDuration / done
	}
	prevStatus := strings.TrimSpace(strings.ToLower(status))
	nextStatus := prevStatus
	completedAt := int64(0)
	// Admin cancel is terminal: never resurrect to completed on a late worker retry
	// (that re-opens campaignAcceptsSettle and pays deferred bounties).
	if prevStatus != "cancelled" {
		if budgetRuns > 0 && done >= budgetRuns {
			live, lerr := s.countLivePoolWork(ctx, campaignID)
			if lerr != nil {
				return false, lerr
			}
			native, nerr := s.countOpenNativeWork(ctx, campaignID)
			if nerr != nil {
				return false, nerr
			}
			if live == 0 && native == 0 {
				nextStatus = "completed"
				completedAt = now
			}
		}
		if budgetSeconds > 0 && startedAt > 0 && now-startedAt >= int64(budgetSeconds) {
			// Wall clock ends new claims. A leased shard or an accepted
			// replay_pending submission is already live work. Cancelling
			// replay_pending dropped a crash accepted before the deadline.
			if _, err := s.DB.ExecContext(ctx,
				`UPDATE fuzz_work_items SET status='cancelled', updated_at=?
				 WHERE campaign_id=? AND status='pending'`,
				now, campaignID); err != nil {
				return false, err
			}
			live, lerr := s.countLivePoolWork(ctx, campaignID)
			if lerr != nil {
				return false, lerr
			}
			native, nerr := s.countOpenNativeWork(ctx, campaignID)
			if nerr != nil {
				return false, nerr
			}
			if live == 0 && native == 0 {
				nextStatus = "completed"
				completedAt = now
			}
		}
		if nextStatus != "completed" && noteHuntCoverageProgress(cfg, summary, budgetRuns, done, stallEdges, crashClass) {
			live, lerr := s.countLivePoolWork(ctx, campaignID)
			if lerr != nil {
				return false, lerr
			}
			native, nerr := s.countOpenNativeWork(ctx, campaignID)
			if nerr != nil {
				return false, nerr
			}
			if live == 0 && native == 0 {
				nextStatus = "completed"
				completedAt = now
			}
		}
	}
	_, err = s.DB.ExecContext(ctx,
		`UPDATE fuzz_campaigns
		 SET status=?, summary_json=?, completed_at=CASE WHEN ?='completed' AND completed_at=0 THEN ? ELSE completed_at END
		 WHERE id=?`,
		nextStatus, marshalSummaryJSON(summary), nextStatus, completedAt, campaignID)
	return nextStatus == "completed", err
}

// countCrashClassFindings mirrors fuzzengine.IsCrashClass without scanning every row in Go.
func (s *Service) countCrashClassFindings(ctx context.Context, campaignID string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=? AND (
		  lower(finding_type) IN (
		    'crash','hang','timeout','timeout_hang','asan','ubsan','msan','tsan',
		    'memory','memory_error','leak','oom','segfault','sigsegv','abort',
		    'native_crash','heap_overflow','stack_overflow','use_after_free'
		  )
		  OR lower(finding_type) LIKE '%crash%'
		  OR lower(finding_type) LIKE '%hang%'
		  OR lower(finding_type) LIKE '%asan%'
		  OR lower(finding_type) LIKE '%ubsan%'
		  OR lower(finding_type) LIKE '%msan%'
		  OR lower(finding_type) LIKE '%tsan%'
		  OR lower(finding_type) LIKE '%segfault%'
		  OR lower(finding_type) LIKE '%sigsegv%'
		  OR lower(finding_type) LIKE '%oom%'
		  OR lower(finding_type) LIKE '%leak%'
		  OR lower(finding_type) LIKE '%memory%'
		  OR lower(finding_type) LIKE '%timeout%'
		  OR lower(finding_type) LIKE '%abort%'
		)`, campaignID).Scan(&n)
	return n, err
}

// PoolStats returns aggregate stats for public/coordinator metrics.
func (s *Service) PoolStats(ctx context.Context) (map[string]any, error) {
	var campaigns, running, workPending, workDone int
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaigns`).Scan(&campaigns)
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_campaigns WHERE status='running'`).Scan(&running)
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_work_items WHERE status='pending'`).Scan(&workPending)
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_work_items WHERE status='done'`).Scan(&workDone)
	var replayPending int
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_work_items WHERE status=?`, workStatusReplayPending).Scan(&replayPending)
	qPending, qProcessing, qFailed, _ := s.HuntReplayQueueStats(ctx)
	return map[string]any{
		"ok":                  true,
		"pool_fuzz":           true,
		"campaigns_total":     campaigns,
		"campaigns_running":   running,
		"work_pending":        workPending,
		"work_done":           workDone,
		"hunt_replay_pending": replayPending,
		"hunt_replay_queue": map[string]any{
			"pending":    qPending,
			"processing": qProcessing,
			"failed":     qFailed,
		},
		"clean_floor": CleanEdgesFloorStats(),
	}, nil
}

// CampaignProgress returns live pool progress for one marketplace campaign (public read).
func (s *Service) CampaignProgress(ctx context.Context, campaignID string) (map[string]any, error) {
	return s.campaignProgress(ctx, campaignID, false)
}

// CampaignProgressOwner is for authenticated Orders publish / admin owners — skips the
// public marketplace filter so owners are not told "not found" for their own campaign
// (field confusion when ids match gate heuristics or status is non-marketplace).
func (s *Service) CampaignProgressOwner(ctx context.Context, campaignID string) (map[string]any, error) {
	return s.campaignProgress(ctx, campaignID, true)
}

func (s *Service) campaignProgress(ctx context.Context, campaignID string, ownerAccess bool) (map[string]any, error) {
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return nil, fmt.Errorf("poolfuzz: campaign id required")
	}
	_ = s.reconcileCampaignNativePending(ctx, campaignID)
	var status, title, ownerRef, summaryJSON, cfgJSON, campaignType string
	var budgetRuns int
	var completedAt int64
	err := s.DB.QueryRowContext(ctx,
		`SELECT status, title, owner_ref, budget_runs, summary_json, config_json, completed_at, COALESCE(campaign_type,'') FROM fuzz_campaigns WHERE id=?`,
		campaignID).Scan(&status, &title, &ownerRef, &budgetRuns, &summaryJSON, &cfgJSON, &completedAt, &campaignType)
	if err == sql.ErrNoRows {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	cfg := parseConfigJSON(cfgJSON)
	if !ownerAccess && !IsPublicProgressVisible(status, campaignID, title, ownerRef, cfg) {
		// Same as missing — do not enumerate private/internal campaigns (M9).
		return nil, sql.ErrNoRows
	}
	summary := parseConfigJSON(summaryJSON)
	runsDone := runsDoneForCampaign(ctx, s.DB, campaignID, summary)
	var failedChecks int
	_ = s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status='done' AND result_ok=0`,
		campaignID).Scan(&failedChecks)
	runsOK := runsDone - failedChecks
	if runsOK < 0 {
		runsOK = 0
	}
	// findings = crash-class only (honest customer metric). Dig detector/property
	// rows inflate fuzz_findings; counting them here used to poison node reports
	// as warn_pool_findings / gate FAIL with "500 findings" and 0 crashes.
	var findingsTotal int
	_ = s.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_findings WHERE campaign_id=?`, campaignID).Scan(&findingsTotal)
	findings, _ := s.countCrashClassFindings(ctx, campaignID)
	var workPending, workLeased int
	_ = s.DB.QueryRowContext(ctx,
		`SELECT
		   COALESCE(SUM(CASE WHEN status='pending' THEN 1 ELSE 0 END),0),
		   COALESCE(SUM(CASE WHEN status IN ('leased','replay_pending') THEN 1 ELSE 0 END),0)
		 FROM fuzz_work_items WHERE campaign_id=?`, campaignID).Scan(&workPending, &workLeased)
	displayStatus := status
	nativeOpen, nativeErr := s.countOpenNativeWork(ctx, campaignID)
	if nativeErr != nil {
		nativeOpen = 1
	}
	if budgetRuns > 0 && runsDone >= budgetRuns && displayStatus == "running" && workLeased == 0 && workPending == 0 && nativeOpen == 0 {
		displayStatus = "completed"
		// Persist so list/marketplace stop treating budget-done campaigns as diggable.
		// Display-only completed left coordinator status=running with stale summary
		// runs_done=0 and resurrected "ETA warming up" zombies after node close.
		// A leased shard, a pending shard, replay_pending, or native repro still
		// open means this read must not complete the campaign.
		now := time.Now().Unix()
		summary["runs_done"] = runsDone
		summary["failed_checks"] = failedChecks
		summary["unique_crashes"] = findings
		summary["crash_count"] = findings
		_, _ = s.DB.ExecContext(ctx,
			`UPDATE fuzz_campaigns
			 SET status='completed',
			     summary_json=?,
			     completed_at=CASE WHEN completed_at=0 THEN ? ELSE completed_at END
			 WHERE id=? AND status='running'`,
			marshalSummaryJSON(summary), now, campaignID)
		completedAt = now
	}
	publicTitle := title
	if !ownerAccess {
		publicTitle = PublicCampaignTitle(campaignID, campaignType)
	}
	out := map[string]any{
		"ok":             true,
		"id":             campaignID,
		"title":          publicTitle,
		"status":         displayStatus,
		"budget_runs":    budgetRuns,
		"runs_done":      runsDone,
		"runs_ok":        runsOK,
		"failed_checks":  failedChecks,
		"findings":       findings,
		"findings_total": findingsTotal,
		// Shard/queue hints so Orders pulse can show fleet activity before settle ACK.
		"work_pending":   workPending,
		"work_leased":    workLeased,
		"native_pending": nativeOpen,
		"completed_at":   completedAt,
		"new_edges":      intFromJSON(summary["new_edges"]),
		"new_paths":      intFromJSON(summary["new_paths"]),
	}
	if !ownerAccess {
		delete(out, "findings")
		delete(out, "findings_total")
		delete(out, "failed_checks")
	}
	if stalled, _ := summary["coverage_stalled"].(bool); stalled {
		out["coverage_stalled"] = true
		out["complete_reason"] = summary["complete_reason"]
	}
	return out, nil
}

func derivePoolInputs(inputN uint64, cfg map[string]any) (uint64, []byte) {
	if fuzzengine.ParseInputMode(cfg) == fuzzengine.InputModeBytes {
		b := fuzzengine.DeriveInputBytes(inputN, cfg)
		return fuzzengine.PackInputBytesToU64(b), b
	}
	seeds := fuzzengine.ParseSeedCorpus(cfg)
	if fuzzengine.MutationRounds(cfg) == 0 && len(seeds) > 0 {
		u := seeds[inputN%uint64(len(seeds))]
		return u, nil
	}
	u := fuzzengine.DeriveInput(inputN, cfg)
	return u, nil
}

func derivePoolInput(inputN uint64, cfg map[string]any) uint64 {
	u, _ := derivePoolInputs(inputN, cfg)
	return u
}

func perRunHMCFromConfig(cfg map[string]any) float64 {
	if IsHuntCampaign(cfg) {
		return perShardHMCFromConfig(cfg)
	}
	if cfg == nil {
		return 0
	}
	budget := floatFromJSON(cfg["budget_hmc"])
	runs := intFromJSON(cfg["budget_runs"])
	if budget <= 0 || runs < 8 {
		return 0
	}
	share := 0.20
	if strings.TrimSpace(jsonString(cfg["escrow_split"])) == "50_50" {
		share = 0.50
	}
	return (budget * share) / float64(runs)
}

func wasmHexFromConfig(cfg map[string]any) string {
	return strings.TrimSpace(jsonString(cfg["wasm_check_hex"]))
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func intFromJSON(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	default:
		return 0
	}
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n]
}

package main

import (
	"context"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"hackme/internal/fuzzartifacts"
	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzingcli"
	"hackme/internal/fuzzreport"
	"hackme/internal/logsafe"
	"hackme/internal/poolfuzz"
	"hackme/internal/sandbox"
)

type fuzzAutoCampaign struct {
	ID            string
	TaskID        string
	Status        string
	OwnerRef      string
	BudgetRuns    int
	BudgetSeconds int
	StartedAt     int64
	CreatedAt     int64
	ConfigJSON    string
	SummaryJSON   string
}

func fuzzAutorunTickInterval() time.Duration {
	interval := 2 * time.Second
	if s := strings.TrimSpace(os.Getenv("HACKME_FUZZ_AUTORUN_TICK_SEC")); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= 60 {
			interval = time.Duration(n) * time.Second
		}
	}
	return interval
}

// huntLocalAutorunEnabled is independent of Dig/pool autorun. The public hub
// keeps HACKME_FUZZ_AUTORUN=0 so miners run pool campaigns; paid hunt_diff and
// other hunt_local_runner campaigns still need a coordinator replay tick.
func huntLocalAutorunEnabled() bool {
	return envBool("HACKME_HUNT_LOCAL_AUTORUN", true)
}

func (a *app) startFuzzAutoRunner(ctx context.Context) {
	fuzzOn := envBool("HACKME_FUZZ_AUTORUN", true)
	huntOn := huntLocalAutorunEnabled()
	if !fuzzOn {
		log.Printf("fuzz autorunner: disabled (HACKME_FUZZ_AUTORUN=0)")
	}
	if !fuzzOn && !huntOn {
		return
	}
	interval := fuzzAutorunTickInterval()
	if fuzzOn {
		log.Printf("fuzz autorunner: enabled tick=%s", interval)
	} else {
		log.Printf("hunt local autorunner: enabled tick=%s (Dig autorun off)", interval)
	}
	go a.finalizeStrandedLocalEscrows(ctx)
	go func() {
		t := time.NewTicker(interval)
		defer t.Stop()
		lastCleanup := time.Now().Unix()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if fuzzOn {
					if err := a.fuzzAutoRunnerTick(ctx); err != nil {
						log.Printf("fuzz autorunner tick error: %v", err)
					}
					if err := a.fuzzNativeBridgeTick(ctx); err != nil {
						log.Printf("fuzz native bridge tick error: %v", err)
					}
				} else if huntOn {
					if err := a.huntLocalAutoRunnerTick(ctx); err != nil {
						log.Printf("hunt local autorunner tick error: %v", err)
					}
				}
				if !fuzzOn {
					continue
				}
				cleanupEverySec := int64(60)
				if s := strings.TrimSpace(os.Getenv("HACKME_FUZZ_RETENTION_INTERVAL_SEC")); s != "" {
					if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 10 && n <= 86400 {
						cleanupEverySec = n
					}
				}
				now := time.Now().Unix()
				if now-lastCleanup >= cleanupEverySec {
					if err := a.fuzzAutoCleanup(ctx); err != nil {
						log.Printf("fuzz autorunner cleanup error: %v", err)
					}
					lastCleanup = now
				}
			}
		}
	}()
}

// huntLocalAutoRunnerTick runs coordinator Hunt replay only. It does not lease
// local Dig work, register pool campaigns, or flip hunt_diff onto pool workers.
func (a *app) huntLocalAutoRunnerTick(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx,
		`SELECT id, task_id, status, budget_runs, budget_seconds, started_at, created_at, config_json, summary_json
		 FROM fuzz_campaigns
		 WHERE status IN ('planned','running')
		 ORDER BY created_at ASC
		 LIMIT 200`)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := time.Now().Unix()
	for rows.Next() {
		var c fuzzAutoCampaign
		if err := rows.Scan(&c.ID, &c.TaskID, &c.Status, &c.BudgetRuns, &c.BudgetSeconds, &c.StartedAt, &c.CreatedAt, &c.ConfigJSON, &c.SummaryJSON); err != nil {
			return err
		}
		cfg := parseMapJSON(c.ConfigJSON)
		if a.escrowV2LaunchIncomplete(ctx, c.ID) {
			continue
		}
		if a.escrowV2OpenRequired(ctx) && c.BudgetRuns > 0 {
			if esc, err := a.chain.GetFuzzEscrow(ctx, c.ID); err != nil || esc == nil || !strings.EqualFold(strings.TrimSpace(esc.Status), "open") {
				continue
			}
		}
		if !huntLocalAutorunCampaign(cfg) {
			continue
		}
		status := strings.TrimSpace(strings.ToLower(c.Status))
		if status == "planned" {
			status = "running"
		}
		if status != "running" {
			continue
		}
		if err := a.huntLocalAutorunTick(ctx, c, cfg, now); err != nil {
			log.Printf("hunt local autorun error campaign=%s: %v", c.ID, err)
		}
	}
	return rows.Err()
}

func (a *app) fuzzAutoRunnerTick(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx,
		`SELECT id, task_id, status, budget_runs, budget_seconds, started_at, created_at, config_json, summary_json
		 FROM fuzz_campaigns
		 WHERE status IN ('planned','running')
		 ORDER BY created_at ASC
		 LIMIT 200`)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := time.Now().Unix()
	for rows.Next() {
		var c fuzzAutoCampaign
		if err := rows.Scan(&c.ID, &c.TaskID, &c.Status, &c.BudgetRuns, &c.BudgetSeconds, &c.StartedAt, &c.CreatedAt, &c.ConfigJSON, &c.SummaryJSON); err != nil {
			return err
		}
		cfg := parseMapJSON(c.ConfigJSON)
		if a.escrowV2LaunchIncomplete(ctx, c.ID) {
			continue
		}
		if a.escrowV2OpenRequired(ctx) && c.BudgetRuns > 0 {
			if esc, err := a.chain.GetFuzzEscrow(ctx, c.ID); err != nil || esc == nil || !strings.EqualFold(strings.TrimSpace(esc.Status), "open") {
				continue
			}
		}
		if v, ok := cfg["auto_runner"]; ok && !truthy(cfg["pool_fallback_local"]) {
			if strings.EqualFold(strings.TrimSpace(toString(v)), "0") || strings.EqualFold(strings.TrimSpace(toString(v)), "false") {
				continue
			}
		}
		if poolEscrowMirrorCampaign(cfg) {
			// Paid pool order run by the hub: only mirror its progress (throttled).
			a.syncPoolOrderMirror(ctx, c.ID, now)
			continue
		}
		if poolDistributedCampaign(cfg) {
			if sum := parseMapJSON(c.SummaryJSON); toString(sum["pool_register_status"]) == "pool_register_failed" {
				// Failed before this build had the fallback (or the flip did not stick): run it here.
				a.poolFallbackToLocal(ctx, c.ID, toString(sum["pool_register_error"]))
				continue // next tick sees the local config
			}
			_ = a.syncPoolFuzzCampaign(ctx, c)
			continue
		}
		if huntLocalAutorunCampaign(cfg) {
			status := strings.TrimSpace(strings.ToLower(c.Status))
			if status == "planned" {
				status = "running"
			}
			if status == "running" {
				if err := a.huntLocalAutorunTick(ctx, c, cfg, now); err != nil {
					log.Printf("hunt local autorun error campaign=%s: %v", c.ID, err)
				}
			}
			continue
		}
		status := strings.TrimSpace(strings.ToLower(c.Status))
		if status == "planned" {
			status = "running"
			if c.StartedAt == 0 {
				c.StartedAt = now
			}
		}
		if status != "running" {
			continue
		}
		if _, err := a.db.ExecContext(ctx,
			`UPDATE fuzz_campaigns
			 SET status=?, started_at=CASE WHEN started_at=0 THEN ? ELSE started_at END
			 WHERE id=?`,
			status, now, c.ID); err != nil {
			return err
		}
		if err := a.ensureWorkItemsForCampaign(ctx, c, cfg, now); err != nil {
			return err
		}
		leaseOwner := "local-" + a.nodeID
		workBudget := 8
		if v, ok := cfg["worker_batch"]; ok {
			if n := intFromAny(v); n > 0 && n <= 256 {
				workBudget = n
			}
		}
		for i := 0; i < workBudget; i++ {
			it, ok, err := a.claimWorkItem(ctx, c.ID, leaseOwner, now)
			if err != nil {
				return err
			}
			if !ok {
				break
			}
			if fuzzengine.GuidedSchedulingEnabled(cfg) {
				pf := &poolfuzz.Service{DB: a.db}
				if _, _, _, err := pf.LockGuidedWorkItem(ctx, c.ID, it.ID, it.InputN, cfg, leaseOwner, now); err != nil {
					log.Printf("fuzz guided lock error campaign=%s item=%d: %v", c.ID, it.ID, err)
					continue
				}
			}
			if err := a.executeWorkItem(ctx, c, cfg, it, now); err != nil {
				log.Printf("fuzz worker execute error campaign=%s item=%d: %v", c.ID, it.ID, err)
			}
		}
		if err := a.recomputeCampaignProgress(ctx, c.ID, now); err != nil {
			return err
		}
	}
	return rows.Err()
}

type fuzzWorkItem struct {
	ID       int64
	Campaign string
	InputN   uint64
	Attempts int
}

func (a *app) ensureWorkItemsForCampaign(ctx context.Context, c fuzzAutoCampaign, cfg map[string]any, now int64) error {
	if c.BudgetRuns <= 0 {
		return nil
	}
	queueDepth := 128
	if v, ok := cfg["queue_depth"]; ok {
		if n := intFromAny(v); n > 0 && n <= 10000 {
			queueDepth = n
		}
	}
	var existing int
	if err := a.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=?`,
		c.ID).Scan(&existing); err != nil {
		return err
	}
	if existing >= c.BudgetRuns {
		return nil
	}
	toCreate := c.BudgetRuns - existing
	if toCreate > queueDepth {
		toCreate = queueDepth
	}
	for i := 0; i < toCreate; i++ {
		inputN := uint64(existing + i + 1)
		_, err := a.db.ExecContext(ctx,
			`INSERT OR IGNORE INTO fuzz_work_items
			 (campaign_id, input_n, status, attempts, last_error, lease_owner, lease_until, result_ok, duration_ms, created_at, updated_at)
			 VALUES (?, ?, 'pending', 0, '', '', 0, 0, 0, ?, ?)`,
			c.ID, inputN, now, now)
		if err != nil {
			return err
		}
	}
	return nil
}

func (a *app) claimWorkItem(ctx context.Context, campaignID, owner string, now int64) (fuzzWorkItem, bool, error) {
	var out fuzzWorkItem
	maxAttempts := retentionLimitFromEnv("HACKME_FUZZ_WORK_MAX_ATTEMPTS", 4, 20)
	var id int64
	var inputN uint64
	var attempts int
	err := a.db.QueryRowContext(ctx,
		`SELECT id, input_n, attempts
		 FROM fuzz_work_items
		 WHERE campaign_id=?
		   AND attempts < ?
		   AND (
		      status='pending' OR
		      (status='leased' AND lease_until < ?)
		   )
		 ORDER BY id ASC
		 LIMIT 1`,
		campaignID, maxAttempts, now).Scan(&id, &inputN, &attempts)
	if err == sql.ErrNoRows {
		return out, false, nil
	}
	if err != nil {
		return out, false, err
	}
	leaseSec := retentionLimitFromEnv("HACKME_FUZZ_WORK_LEASE_SEC", 10, 300)
	res, err := a.db.ExecContext(ctx,
		`UPDATE fuzz_work_items
		 SET status='leased', lease_owner=?, lease_until=?, updated_at=?
		 WHERE id=? AND (status='pending' OR (status='leased' AND lease_until < ?))`,
		owner, now+int64(leaseSec), now, id, now)
	if err != nil {
		return out, false, err
	}
	aff, _ := res.RowsAffected()
	if aff == 0 {
		return out, false, nil
	}
	out = fuzzWorkItem{ID: id, Campaign: campaignID, InputN: inputN, Attempts: attempts}
	return out, true, nil
}

func decodeCampaignWasm(cfg map[string]any) []byte {
	hexStr := strings.TrimSpace(toString(cfg["wasm_check_hex"]))
	if hexStr == "" {
		return nil
	}
	b, err := hex.DecodeString(hexStr)
	if err != nil {
		return nil
	}
	return b
}

func (a *app) loadCampaignWasm(ctx context.Context, c fuzzAutoCampaign, cfg map[string]any) []byte {
	if wb := decodeCampaignWasm(cfg); len(wb) > 0 {
		return wb
	}
	taskID := strings.TrimSpace(toString(cfg["task_id"]))
	if taskID == "" {
		taskID = strings.TrimSpace(c.TaskID)
	}
	if strings.TrimSpace(taskID) == "" {
		return nil
	}
	var manifest string
	if err := a.db.QueryRowContext(ctx, `SELECT manifest_json FROM tasks WHERE id=? LIMIT 1`, taskID).Scan(&manifest); err != nil {
		return nil
	}
	wb, err := a.chain.WasmCheckFromManifestJSON([]byte(manifest))
	if err != nil {
		return nil
	}
	return wb
}

func (a *app) executeWorkItem(ctx context.Context, c fuzzAutoCampaign, cfg map[string]any, it fuzzWorkItem, now int64) error {
	start := time.Now()
	timeoutMS := retentionLimitFromEnv("HACKME_FUZZ_WORK_TIMEOUT_MS", 350, 5000)
	if v, ok := cfg["work_timeout_ms"]; ok {
		if n := intFromAny(v); n >= 50 && n <= 10000 {
			timeoutMS = n
		}
	}
	cfg = fuzzengine.NormalizeCampaignConfig(cfg, strings.TrimSpace(toString(cfg["campaign_type"])))
	execPer := fuzzengine.ExecPerUnit(cfg)
	sem := fuzzengine.ParseCheckSemantics(cfg)
	pf := &poolfuzz.Service{DB: a.db}

	var actualInput uint64
	var inputBytes []byte
	var seeds []fuzzengine.PoolCorpusSeed
	var err error
	if fuzzengine.GuidedSchedulingEnabled(cfg) {
		actualInput, inputBytes, err = pf.ExpectedInputsForWork(ctx, c.ID, it.ID, it.InputN, cfg)
		if err != nil {
			return err
		}
		seeds, err = pf.SeedsForWorkItem(ctx, c.ID, it.ID, cfg)
		if err != nil {
			return err
		}
	} else {
		actualInput = deriveFuzzInput(it.InputN, cfg)
		if fuzzengine.ParseInputMode(cfg) == fuzzengine.InputModeBytes {
			inputBytes = fuzzengine.DeriveInputBytes(it.InputN, cfg)
			actualInput = fuzzengine.PackInputBytesToU64(inputBytes)
		}
	}

	wasm := a.loadCampaignWasm(ctx, c, cfg)
	wasmPath := ""
	if len(wasm) > 0 {
		wasmPath = fuzzartifacts.WriteWasmHex(c.ID, hex.EncodeToString(wasm))
	}

	pass := true
	var execErr error
	checkRet := int32(0)
	recordFinding := false
	findingU := actualInput
	findingB := inputBytes

	if len(wasm) == 0 {
		pass = (actualInput%17 != 0)
		if !pass {
			recordFinding = true
		}
	} else if execPer > 1 {
		sess, openErr := sandbox.OpenCheckSession(ctx, wasm)
		if openErr != nil {
			return openErr
		}
		sess.SetPerCall(time.Duration(timeoutMS) * time.Millisecond)
		defer sess.Close()
		//lint:ignore ST1008 shape is fixed by the callback fuzzengine.EvalSegment accepts
		runOne := func(runCtx context.Context, inU uint64, inB []byte) (int32, string, error, []byte) {
			if len(inB) > 0 {
				out, invokeErr := sess.OutcomeInput(runCtx, inB)
				if invokeErr != nil {
					return 0, invokeErr.Error(), invokeErr, nil
				}
				return out.CheckI32(), "", nil, out.EdgeBitmap
			}
			if inU != 0 {
				out, invokeErr := sess.Outcome(runCtx, inU)
				if invokeErr != nil {
					return 0, invokeErr.Error(), invokeErr, nil
				}
				return out.CheckI32(), "", nil, out.EdgeBitmap
			}
			if len(inputBytes) > 0 {
				out, invokeErr := sess.OutcomeInput(runCtx, inputBytes)
				if invokeErr != nil {
					return 0, invokeErr.Error(), invokeErr, nil
				}
				return out.CheckI32(), "", nil, out.EdgeBitmap
			}
			out, invokeErr := sess.Outcome(runCtx, actualInput)
			if invokeErr != nil {
				return 0, invokeErr.Error(), invokeErr, nil
			}
			return out.CheckI32(), "", nil, out.EdgeBitmap
		}
		segCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS*execPer)*time.Millisecond)
		seg := fuzzengine.EvalSegment(segCtx, it.InputN, cfg, seeds, sem, runOne)
		cancel()
		pass = seg.Pass
		recordFinding = seg.RecordFinding
		checkRet = seg.CheckResult
		if seg.Trap != "" {
			execErr = fmt.Errorf("%s", seg.Trap)
		}
		findingU = actualInput
		findingB = inputBytes
		if recordFinding {
			findingU = seg.FindingInputU
			findingB = seg.FindingInputB
		}
		for _, cov := range seg.ExecCoverage {
			if err := a.recordCoverageSample(ctx, c.ID, cov.Edge, cov.Path, now); err != nil {
				return err
			}
		}
	} else {
		runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
		defer cancel()
		var edgeBitmap []byte
		if len(inputBytes) > 0 {
			out, invokeErr := sandbox.InvokeCheckOutcomeInput(runCtx, wasm, inputBytes)
			execErr = invokeErr
			if invokeErr == nil {
				checkRet = out.CheckI32()
			}
			edgeBitmap = out.EdgeBitmap
		} else {
			out, invokeErr := sandbox.InvokeCheckOutcome(runCtx, wasm, actualInput)
			execErr = invokeErr
			if invokeErr == nil {
				checkRet = out.CheckI32()
			}
			edgeBitmap = out.EdgeBitmap
		}
		pass, recordFinding = fuzzengine.EvalCheck(sem, checkRet, execErr)
		if err := a.recordCoverageBuckets(ctx, c.ID, cfg, actualInput, inputBytes, edgeBitmap, now); err != nil {
			return err
		}
	}

	durationMS := int(time.Since(start).Milliseconds())
	if durationMS < 0 {
		durationMS = 0
	}
	if execErr != nil && execPer <= 1 {
		if sem == fuzzengine.SemanticsInvariant {
			_ = a.insertWorkerFindingClassified(ctx, c.ID, it.InputN, actualInput, inputBytes, now,
				fuzzengine.FindingInvariantFailClose, "medium",
				"invariant check fail-closed", wasmPath, cfg)
			_, _ = a.db.ExecContext(ctx,
				`UPDATE fuzz_work_items
				 SET status='done', attempts=attempts+1, result_ok=0, last_error=?, lease_owner='', lease_until=0, updated_at=?
				 WHERE id=?`,
				sealedExecNote(cfg, execErr), now, it.ID)
			return nil
		}
		_ = a.insertWorkerWasmAnomaly(ctx, c.ID, it.InputN, actualInput, now, execErr, len(wasm) > 0, wasmPath, cfg)
		maxAttempts := retentionLimitFromEnv("HACKME_FUZZ_WORK_MAX_ATTEMPTS", 4, 20)
		nextStatus := "pending"
		if it.Attempts+1 >= maxAttempts {
			nextStatus = "failed"
		}
		_, _ = a.db.ExecContext(ctx,
			`UPDATE fuzz_work_items
			 SET status=?, attempts=attempts+1, last_error=?, lease_owner='', lease_until=0, updated_at=?
			 WHERE id=?`,
			nextStatus, sealedExecNote(cfg, execErr), now, it.ID)
		return nil
	}
	if _, err := a.db.ExecContext(ctx,
		`UPDATE fuzz_work_items
		 SET status='done', attempts=attempts+1, result_ok=?, duration_ms=?, last_error=?, lease_owner='', lease_until=0, updated_at=?
		 WHERE id=?`,
		boolToInt(pass), durationMS, strings.TrimSpace(func() string {
			if execErr != nil {
				return execErr.Error()
			}
			return ""
		}()), now, it.ID); err != nil {
		return err
	}
	if fuzzengine.GuidedSchedulingEnabled(cfg) {
		obsU, obsB := actualInput, inputBytes
		if recordFinding {
			obsU, obsB = findingU, findingB
		}
		_ = pf.ObserveCorpusHit(ctx, c.ID, obsU, obsB, recordFinding, now)
	}
	if recordFinding {
		if sem == fuzzengine.SemanticsInvariant {
			trap := ""
			if execErr != nil {
				trap = execErr.Error()
			}
			ft, sev, title := fuzzengine.ClassifyInvariant(findingU, checkRet, trap)
			if err := a.insertWorkerFindingClassified(ctx, c.ID, it.InputN, findingU, findingB, now, ft, sev, title, wasmPath, cfg); err != nil {
				return err
			}
		} else if err := a.insertWorkerWasmCheckFail(ctx, c.ID, it.InputN, findingU, findingB, now, len(wasm) > 0, sem, wasmPath, cfg); err != nil {
			return err
		}
	}
	_ = checkRet
	return nil
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

func (a *app) recordCoverageSample(ctx context.Context, campaignID string, edge, path int, now int64) error {
	_, err := a.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'edge', ?, ?)`,
		campaignID, edge, now)
	if err != nil {
		return err
	}
	_, err = a.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, 'path', ?, ?)`,
		campaignID, path, now)
	return err
}

func (a *app) recordCoverageBuckets(ctx context.Context, campaignID string, cfg map[string]any, input uint64, inputBytes []byte, edgeBitmap []byte, now int64) error {
	edge, path := fuzzengine.CoverageBucketsForExec(cfg, input, inputBytes, edgeBitmap)
	return a.recordCoverageSample(ctx, campaignID, edge, path, now)
}

func classifyWasmTrap(inputN uint64, execErr error, hasWasm bool) (findingType, severity, title string) {
	if execErr == nil {
		return "", "", ""
	}
	return fuzzengine.ClassifyWasmTrap(inputN, execErr.Error(), hasWasm)
}

func (a *app) insertWorkerFindingClassified(ctx context.Context, campaignID string, inputN, actualInput uint64, inputBytes []byte, now int64, findingType, severity, title, wasmPath string, cfg map[string]any) error {
	var inputSHA, artifactPath, repro string
	sealPub := fuzzreport.Pub(cfg)
	if len(inputBytes) > 0 {
		inputSHA = fuzzengine.InputBytesSHA256(inputBytes)
		if sealPub == nil {
			artifactPath = fuzzartifacts.WriteInputBytes(campaignID, inputSHA, inputBytes)
			repro = fuzzengine.ReproCmdBytes(wasmPath, inputBytes)
		}
	} else {
		inputSHA = fuzzInputSHA256(actualInput)
		if sealPub == nil {
			artifactPath = fuzzartifacts.WriteInput(campaignID, inputSHA, actualInput)
			repro = fuzzengine.ReproCmdTool(wasmPath, actualInput)
		}
	}
	rawSHA := inputSHA
	if sealPub != nil {
		inputSHA = fuzzreport.InputFingerprint(campaignID, rawSHA)
	}
	triage := fuzzengine.ClassifyFinding(findingType, severity)
	findingID := fmt.Sprintf("finding-worker-%s-%d-%d", campaignID, inputN, now)
	detail := map[string]any{
		"source":        "fuzz_worker_pipeline_v3",
		"input_n":       inputN,
		"actual_input":  actualInput,
		"input_mode":    string(fuzzengine.ParseInputMode(cfg)),
		"input_len":     len(inputBytes),
		"timestamp":     now,
		"triage_class":  triage.Class,
		"triage_label":  triage.Label,
		"zero_day_hint": triage.ZeroDayHint,
	}
	// The semantics a finding was produced under decides what it MEANS: under
	// detector semantics a non-zero check is the signal, under pow_gate a zero
	// one is. Recording it with the finding is the only way a report can say so
	// later — the campaign config is long gone by then.
	detail["check_semantics"] = string(fuzzengine.ParseCheckSemantics(cfg))
	op, itemID, qty := wasmCheckInputParts(actualInput)
	detail["op_type"] = op
	detail["item_id"] = itemID
	detail["quantity"] = qty
	if len(inputBytes) > 0 {
		detail["input_hex"] = fuzzengine.RedactInputForReport(hex.EncodeToString(inputBytes))
	}
	if cfg != nil {
		if gp := strings.TrimSpace(toString(cfg["guard_pack"])); gp != "" {
			detail["guard_pack"] = gp
			preview := title
			if len(inputBytes) > 0 {
				preview = string(inputBytes)
			}
			detail["explain"] = fuzzingcli.ExplainPackFinding(gp, preview, title)
		}
	}
	storedTitle := title
	detailJSON := marshalMapJSON(detail)
	if sealPub != nil {
		detail["title"] = title
		detail["input_sha256"] = rawSHA
		env, eerr := fuzzreport.Envelope(sealPub, detail, "")
		if eerr != nil {
			return eerr
		}
		detailJSON = env
		storedTitle = "sealed"
		artifactPath = ""
		repro = ""
	}
	if _, err := a.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO fuzz_findings
		 (id, campaign_id, finding_type, severity, title, input_sha256, artifact_path, repro_cmd, detail_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		findingID, campaignID, findingType, severity, storedTitle, inputSHA, artifactPath, repro, detailJSON, now); err != nil {
		return err
	}
	_, _ = a.db.ExecContext(ctx,
		`INSERT INTO fuzz_corpus (campaign_id, input_sha256, first_seen_at, last_seen_at, hits, last_finding_id, artifact_path)
		 VALUES (?, ?, ?, ?, 1, ?, ?)
		 ON CONFLICT(campaign_id, input_sha256) DO UPDATE SET
		   last_seen_at=excluded.last_seen_at,
		   hits=fuzz_corpus.hits+1,
		   last_finding_id=excluded.last_finding_id,
		   artifact_path=CASE WHEN excluded.artifact_path<>'' THEN excluded.artifact_path ELSE fuzz_corpus.artifact_path END`,
		campaignID, inputSHA, now, now, findingID, artifactPath)
	if cfg != nil {
		ib := inputBytes
		if sealPub != nil {
			ib = nil
		} else if len(ib) == 0 {
			ib = make([]byte, 8)
			for i := 0; i < 8; i++ {
				ib[i] = byte(actualInput >> (8 * i))
			}
		}
		a.enqueueNativeReproForFinding(ctx, campaignID, findingID, inputSHA, ib, cfg, now)
	}
	return nil
}

func (a *app) insertWorkerWasmCheckFail(ctx context.Context, campaignID string, inputN, actualInput uint64, inputBytes []byte, now int64, hasWasm bool, sem fuzzengine.CheckSemantics, wasmPath string, cfg map[string]any) error {
	ft, sev, title := fuzzengine.ClassifyCheckFail(actualInput, hasWasm, sem)
	if len(inputBytes) > 0 && sem == fuzzengine.SemanticsDetector {
		title = fuzzengine.BytesDetectorTitle(inputBytes)
	}
	ft, sev = fuzzengine.CustomerGuardFinding(cfg, ft, sev)
	return a.insertWorkerFindingClassified(ctx, campaignID, inputN, actualInput, inputBytes, now, ft, sev, title, wasmPath, cfg)
}

func sealedExecNote(cfg map[string]any, execErr error) string {
	if execErr == nil {
		return ""
	}
	if fuzzreport.Pub(cfg) != nil {
		return "sealed"
	}
	return strings.TrimSpace(execErr.Error())
}

func (a *app) insertWorkerWasmAnomaly(ctx context.Context, campaignID string, inputN, actualInput uint64, now int64, execErr error, hasWasm bool, wasmPath string, cfg map[string]any) error {
	ft, sev, title := classifyWasmTrap(actualInput, execErr, hasWasm)
	triage := fuzzengine.ClassifyFinding(ft, sev)
	detail := map[string]any{
		"source":        "fuzz_worker_pipeline_v2",
		"input_n":       inputN,
		"actual_input":  actualInput,
		"timestamp":     now,
		"trap":          execErr.Error(),
		"triage_class":  triage.Class,
		"triage_label":  triage.Label,
		"zero_day_hint": triage.ZeroDayHint,
	}
	inputSHA := fuzzInputSHA256(actualInput)
	artifactPath := ""
	repro := ""
	if fuzzreport.Pub(cfg) == nil {
		artifactPath = fuzzartifacts.WriteInput(campaignID, inputSHA, actualInput)
		repro = fuzzengine.ReproCmdTool(wasmPath, actualInput)
	}
	title, inputSHA, artifactPath, repro, detailJSON := sealStoredFinding(campaignID, cfg, title, inputSHA, artifactPath, repro, detail)
	findingID := fmt.Sprintf("finding-worker-%s-%d-%d-trap", campaignID, inputN, now)
	if _, err := a.db.ExecContext(ctx,
		`INSERT OR IGNORE INTO fuzz_findings
		 (id, campaign_id, finding_type, severity, title, input_sha256, artifact_path, repro_cmd, detail_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		findingID, campaignID, ft, sev, title, inputSHA, artifactPath, repro, detailJSON, now); err != nil {
		return err
	}
	_, _ = a.db.ExecContext(ctx,
		`INSERT INTO fuzz_corpus (campaign_id, input_sha256, first_seen_at, last_seen_at, hits, last_finding_id, artifact_path)
		 VALUES (?, ?, ?, ?, 1, ?, ?)
		 ON CONFLICT(campaign_id, input_sha256) DO UPDATE SET
		   last_seen_at=excluded.last_seen_at,
		   hits=fuzz_corpus.hits+1,
		   last_finding_id=excluded.last_finding_id,
		   artifact_path=CASE WHEN excluded.artifact_path<>'' THEN excluded.artifact_path ELSE fuzz_corpus.artifact_path END`,
		campaignID, inputSHA, now, now, findingID, artifactPath)
	return nil
}

func (a *app) recomputeCampaignProgress(ctx context.Context, campaignID string, now int64) error {
	var done, crashed, sumDuration int
	if err := a.db.QueryRowContext(ctx,
		`SELECT
		   COALESCE(SUM(CASE WHEN status='done' THEN 1 ELSE 0 END),0),
		   COALESCE(SUM(CASE WHEN status='done' AND result_ok=0 THEN 1 ELSE 0 END),0),
		   COALESCE(SUM(CASE WHEN status='done' THEN duration_ms ELSE 0 END),0)
		 FROM fuzz_work_items
		 WHERE campaign_id=?`, campaignID).Scan(&done, &crashed, &sumDuration); err != nil {
		return err
	}
	var edges, paths int
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_coverage_seen WHERE campaign_id=? AND kind='edge'`, campaignID).Scan(&edges)
	_ = a.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM fuzz_coverage_seen WHERE campaign_id=? AND kind='path'`, campaignID).Scan(&paths)
	var firstFindingAt int64
	_ = a.db.QueryRowContext(ctx, `SELECT COALESCE(MIN(created_at),0) FROM fuzz_findings WHERE campaign_id=?`, campaignID).Scan(&firstFindingAt)
	var budgetRuns, budgetSeconds int
	var startedAt int64
	var status string
	var summaryJSON string
	if err := a.db.QueryRowContext(ctx,
		`SELECT budget_runs, budget_seconds, started_at, status, summary_json FROM fuzz_campaigns WHERE id=?`,
		campaignID).Scan(&budgetRuns, &budgetSeconds, &startedAt, &status, &summaryJSON); err != nil {
		return err
	}
	summary := parseMapJSON(summaryJSON)
	var cfgJSON string
	_ = a.db.QueryRowContext(ctx, `SELECT config_json FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgJSON)
	cfg := parseMapJSON(cfgJSON)
	summary["fuzz_engine"] = fuzzEngineMetaFromConfig(cfg)
	summary["runs_done"] = done
	summary["new_edges"] = edges
	summary["new_paths"] = paths
	summary["failed_checks"] = crashed
	crashClass := 0
	if frows, err := a.db.QueryContext(ctx, `SELECT finding_type FROM fuzz_findings WHERE campaign_id=?`, campaignID); err == nil {
		for frows.Next() {
			var ft string
			if err := frows.Scan(&ft); err == nil && fuzzengine.IsCrashClass(ft) {
				crashClass++
			}
		}
		_ = frows.Close()
	}
	summary["unique_crashes"] = crashClass
	summary["crash_count"] = crashClass
	summary["heartbeat_at"] = now
	if crashed > 0 && firstFindingAt > 0 && startedAt > 0 && firstFindingAt >= startedAt {
		summary["time_to_first_crash_sec"] = int(firstFindingAt - startedAt)
	}
	if done > 0 {
		summary["avg_duration_ms"] = sumDuration / done
	}
	prevStatus := strings.TrimSpace(strings.ToLower(status))
	nextStatus := prevStatus
	completedAt := int64(0)
	// Mirror poolfuzz.Service.recomputeProgress: never resurrect cancelled→completed
	// (that re-opens deferred bounty flush — valax / Dicky incomplete sibling).
	if prevStatus != "cancelled" {
		var live int
		_ = a.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM fuzz_work_items WHERE campaign_id=? AND status IN ('leased','replay_pending')`,
			campaignID).Scan(&live)
		if budgetRuns > 0 && done >= budgetRuns && live == 0 {
			nextStatus = "completed"
			completedAt = now
		}
		if budgetSeconds > 0 && startedAt > 0 && now-startedAt >= int64(budgetSeconds) && live == 0 {
			nextStatus = "completed"
			completedAt = now
		}
	}
	if _, err := a.db.ExecContext(ctx,
		`UPDATE fuzz_campaigns
		 SET status=?, summary_json=?, completed_at=CASE WHEN ?='completed' AND completed_at=0 THEN ? ELSE completed_at END
		 WHERE id=?`,
		nextStatus, marshalMapJSON(summary), nextStatus, completedAt, campaignID); err != nil {
		return err
	}
	if nextStatus == "completed" && strings.TrimSpace(strings.ToLower(status)) != "completed" {
		a.finalizeLocalCampaignEscrow(ctx, campaignID)
	}
	_, err := a.db.ExecContext(ctx,
		`INSERT INTO fuzz_runtime_samples
		 (campaign_id, sampled_at, status, runs_done, new_edges, new_paths, unique_crashes, heartbeat_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		campaignID, now, nextStatus, done, edges, paths, crashed, now)
	return err
}

func retentionLimitFromEnv(key string, def int, max int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	if n < 0 {
		return 0
	}
	if n > max {
		return max
	}
	return n
}

func (a *app) runCampaignRetention(ctx context.Context, campaignID string, maxFindings, maxCorpus, maxSamples int) (int64, error) {
	var deleted int64
	if maxFindings > 0 {
		res, err := a.db.ExecContext(ctx,
			`DELETE FROM fuzz_findings
			 WHERE campaign_id=?
			   AND id IN (
			      SELECT id FROM fuzz_findings
			      WHERE campaign_id=?
			      ORDER BY created_at DESC, id DESC
			      LIMIT -1 OFFSET ?
			   )`,
			campaignID, campaignID, maxFindings)
		if err != nil {
			return deleted, err
		}
		n, _ := res.RowsAffected()
		deleted += n
	}
	if maxCorpus > 0 {
		res, err := a.db.ExecContext(ctx,
			`DELETE FROM fuzz_corpus
			 WHERE campaign_id=?
			   AND input_sha256 IN (
			      SELECT input_sha256 FROM fuzz_corpus
			      WHERE campaign_id=?
			      ORDER BY hits DESC, last_seen_at DESC
			      LIMIT -1 OFFSET ?
			   )`,
			campaignID, campaignID, maxCorpus)
		if err != nil {
			return deleted, err
		}
		n, _ := res.RowsAffected()
		deleted += n
	}
	if maxSamples > 0 {
		res, err := a.db.ExecContext(ctx,
			`DELETE FROM fuzz_runtime_samples
			 WHERE campaign_id=?
			   AND id IN (
			      SELECT id FROM fuzz_runtime_samples
			      WHERE campaign_id=?
			      ORDER BY sampled_at DESC, id DESC
			      LIMIT -1 OFFSET ?
			   )`,
			campaignID, campaignID, maxSamples)
		if err != nil {
			return deleted, err
		}
		n, _ := res.RowsAffected()
		deleted += n
		workCap := maxSamples * 2
		if workCap < 1000 {
			workCap = 1000
		}
		res, err = a.db.ExecContext(ctx,
			`DELETE FROM fuzz_work_items
			 WHERE campaign_id=?
			   AND id IN (
			      SELECT id FROM fuzz_work_items
			      WHERE campaign_id=?
			      ORDER BY updated_at DESC, id DESC
			      LIMIT -1 OFFSET ?
			   )`,
			campaignID, campaignID, workCap)
		if err != nil {
			return deleted, err
		}
		n, _ = res.RowsAffected()
		deleted += n
	}
	return deleted, nil
}

func (a *app) fuzzAutoCleanup(ctx context.Context) error {
	maxFindings := retentionLimitFromEnv("HACKME_FUZZ_RETENTION_FINDINGS_PER_CAMPAIGN", 5000, 100000)
	maxCorpus := retentionLimitFromEnv("HACKME_FUZZ_RETENTION_CORPUS_PER_CAMPAIGN", 2000, 100000)
	maxSamples := retentionLimitFromEnv("HACKME_FUZZ_RETENTION_RUNTIME_SAMPLES_PER_CAMPAIGN", 2000, 200000)
	if maxFindings == 0 && maxCorpus == 0 && maxSamples == 0 {
		return nil
	}
	rows, err := a.db.QueryContext(ctx, `SELECT id FROM fuzz_campaigns`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var totalDeleted int64
	for rows.Next() {
		var campaignID string
		if err := rows.Scan(&campaignID); err != nil {
			return err
		}
		n, err := a.runCampaignRetention(ctx, campaignID, maxFindings, maxCorpus, maxSamples)
		if err != nil {
			return err
		}
		totalDeleted += n
	}
	if totalDeleted > 0 {
		log.Printf("fuzz cleanup: deleted rows=%d", totalDeleted)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	ttlSec := fuzzArtifactTTLSeconds(7 * 24 * 3600)
	maxBytes := fuzzArtifactMaxBytes(512 * 1024 * 1024)
	artifactRes, err := a.runFuzzArtifactCleanup(ctx, ttlSec, maxBytes)
	if err != nil {
		return err
	}
	if artifactRes.DeletedFiles > 0 {
		log.Printf("fuzz artifact cleanup: deleted_files=%d deleted_bytes=%d kept_files=%d kept_bytes=%d",
			artifactRes.DeletedFiles, artifactRes.DeletedBytes, artifactRes.KeptFiles, artifactRes.KeptBytes)
	}
	return nil
}

// finalizeLocalCampaignEscrow closes the escrow of a campaign that ran on this node when
// it completes: unused runs and the locked bounty go back to the prepaid balance. Local
// completion used to only flip the status, so a finished local order kept its whole
// budget locked with no way to get it back (customer e2e 2026-11-13). Pool campaigns
// close through the coordinator settle drain instead.
func (a *app) finalizeLocalCampaignEscrow(ctx context.Context, campaignID string) {
	if a.chain == nil {
		return
	}
	var cfgRaw string
	if err := a.db.QueryRowContext(ctx, `SELECT COALESCE(config_json,'{}') FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgRaw); err != nil {
		return
	}
	if poolDistributedCampaign(parseMapJSON(cfgRaw)) {
		return
	}
	row, err := a.chain.GetFuzzEscrow(ctx, campaignID)
	if err != nil || row == nil {
		return
	}
	st := strings.ToLower(strings.TrimSpace(row.Status))
	// bounty_paid still holds unpaid run escrow; chain Finalize already accepts it,
	// but the local gate used to refuse and strand refunds (valax).
	if st != "open" && st != "bounty_paid" {
		return
	}
	if _, err := a.chain.FinalizeFuzzEscrow(ctx, campaignID); err != nil {
		log.Printf("fuzz escrow: finalize local campaign %s: %v", logsafe.ID(campaignID), err)
		return
	}
	// Above the economy height Finalize only enqueues. The chain row stays open until
	// the block credits, and the customer transfer waits for that close.
	closed, gerr := a.chain.GetFuzzEscrow(ctx, campaignID)
	if gerr != nil || closed == nil || !strings.EqualFold(strings.TrimSpace(closed.Status), "closed") {
		log.Printf("fuzz escrow: local campaign %s close queued in the next block", logsafe.ID(campaignID))
		return
	}
	log.Printf("fuzz escrow: local campaign %s completed — unused budget returned to prepaid", logsafe.ID(campaignID))
	a.ordersPoolRefundOnClose(ctx, campaignID) // customer-funded (hub): unspent part back to the payer
}

// finalizeStrandedLocalEscrows closes escrows of local campaigns that completed before
// finalizeLocalCampaignEscrow existed (their budget is otherwise locked forever).
func (a *app) finalizeStrandedLocalEscrows(ctx context.Context) {
	if a.db == nil || a.chain == nil {
		return
	}
	rows, err := a.db.QueryContext(ctx,
		`SELECT id FROM fuzz_campaigns WHERE status='completed' AND completed_at > ? ORDER BY completed_at DESC LIMIT 500`,
		time.Now().Add(-90*24*time.Hour).Unix())
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		if ctx.Err() != nil {
			return
		}
		a.finalizeLocalCampaignEscrow(ctx, id)
	}
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	default:
		x := strings.TrimSpace(strings.ToLower(toString(v)))
		return x == "1" || x == "true" || x == "yes"
	}
}

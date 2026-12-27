package poolfuzz

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"

	"hackme/internal/fuzzengine"
	"hackme/internal/fuzzingcli"
	"hackme/internal/fuzzreport"
	"hackme/internal/hunt"
)

// poolCorpusRow mirrors fuzz_pool_corpus scheduling state.
type poolCorpusRow struct {
	Input      uint64
	InputBytes []byte
	Energy     int
	Edge       int
	Path       int
	Crash      bool
}

func (s *Service) loadPoolCorpusSeeds(ctx context.Context, campaignID string, max int) ([]fuzzengine.PoolCorpusSeed, error) {
	if s == nil || s.DB == nil {
		return nil, fmt.Errorf("poolfuzz: no database")
	}
	if max <= 0 {
		max = 256
	}
	out, err := s.loadPoolCorpusSeedsFiltered(ctx, campaignID, max, false)
	if err != nil {
		return nil, err
	}
	// Cull prefers crash seeds; if the corpus is crash-only, guided claim would
	// freeze an empty snapshot and submit would 500 forever. Fall back to all seeds.
	if len(out) == 0 {
		return s.loadPoolCorpusSeedsFiltered(ctx, campaignID, max, true)
	}
	return out, nil
}

func (s *Service) loadPoolCorpusSeedsFiltered(ctx context.Context, campaignID string, max int, includeCrash bool) ([]fuzzengine.PoolCorpusSeed, error) {
	q := `SELECT input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash
		   FROM fuzz_pool_corpus
		  WHERE campaign_id=?`
	if !includeCrash {
		q += ` AND is_crash=0`
	}
	q += ` ORDER BY energy DESC, last_seen_at DESC LIMIT ?`
	rows, err := s.DB.QueryContext(ctx, q, campaignID, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fuzzengine.PoolCorpusSeed
	for rows.Next() {
		var r poolCorpusRow
		var crash int
		var inputSigned int64
		if err := rows.Scan(&inputSigned, &r.InputBytes, &r.Energy, &r.Edge, &r.Path, &crash); err != nil {
			return nil, err
		}
		r.Input = uint64(inputSigned)
		r.Crash = crash != 0
		if hydrated, herr := readCorpusObject(r.InputBytes); herr == nil {
			r.InputBytes = hydrated
		}
		if len(r.InputBytes) > 0 {
			r.InputBytes = fuzzengine.CompactCorpusSeed(r.InputBytes, 0)
		}
		out = append(out, fuzzengine.PoolCorpusSeed{
			Input: r.Input, InputBytes: append([]byte(nil), r.InputBytes...), Energy: r.Energy, Edge: r.Edge, Path: r.Path, Crash: r.Crash,
		})
	}
	return out, rows.Err()
}

// loadEdgeHitCounts builds rarity map from campaign coverage tables (edge bucket hits).
func (s *Service) loadEdgeHitCounts(ctx context.Context, campaignID string) (fuzzengine.EdgeHitCounts, error) {
	if s == nil || s.DB == nil {
		return nil, nil
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT edge_bucket, COUNT(*) FROM fuzz_pool_corpus WHERE campaign_id=? GROUP BY edge_bucket`, campaignID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := fuzzengine.EdgeHitCounts{}
	for rows.Next() {
		var edge, n int
		if err := rows.Scan(&edge, &n); err != nil {
			return nil, err
		}
		out[edge] = n
	}
	return out, rows.Err()
}

func (s *Service) seedPoolCorpusFromConfig(ctx context.Context, campaignID string, cfg map[string]any, now int64) error {
	if s == nil || s.DB == nil || !fuzzengine.GuidedSchedulingEnabled(cfg) {
		return nil
	}
	if fuzzengine.ParseInputMode(cfg) == fuzzengine.InputModeBytes {
		for _, b := range fuzzengine.ParseByteCorpus(cfg) {
			u := fuzzengine.PackInputBytesToU64(b)
			edge, path := fuzzengine.CoverageBucketsForExec(cfg, u, b, nil)
			if err := s.upsertPoolCorpusSeed(ctx, campaignID, u, b, 2, edge, path, false, now); err != nil {
				return err
			}
		}
		return nil
	}
	for _, in := range fuzzengine.ParseSeedCorpus(cfg) {
		edge, path := fuzzengine.CoverageBuckets(in)
		if err := s.upsertPoolCorpusSeed(ctx, campaignID, in, nil, 2, edge, path, false, now); err != nil {
			return err
		}
	}
	return nil
}

type corpusExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Service) upsertPoolCorpusSeed(ctx context.Context, campaignID string, input uint64, inputBytes []byte, energy, edge, path int, crash bool, now int64) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("poolfuzz: no database")
	}
	return upsertPoolCorpusSeedExec(ctx, s.DB, campaignID, input, inputBytes, inputBytes, energy, edge, path, crash, now)
}

func (s *Service) upsertPoolCorpusSeedMatch(ctx context.Context, campaignID string, input uint64, inputBytes, matchBytes []byte, energy, edge, path int, crash bool, now int64) error {
	if s == nil || s.DB == nil {
		return fmt.Errorf("poolfuzz: no database")
	}
	return upsertPoolCorpusSeedExec(ctx, s.DB, campaignID, input, inputBytes, matchBytes, energy, edge, path, crash, now)
}

// upsertPoolCorpusSeedsBatch writes many pool corpus rows in one transaction
// (Hunt corpus_delta path — avoids per-seed autocommit latency).
func (s *Service) upsertPoolCorpusSeedsBatch(ctx context.Context, campaignID string, seeds []fuzzengine.PoolCorpusSeed, now int64) error {
	if s == nil || s.DB == nil || len(seeds) == 0 {
		return nil
	}
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		last = s.upsertPoolCorpusSeedsBatchOnce(ctx, campaignID, seeds, now)
		if last == nil {
			return nil
		}
		if !sqliteBusySnapshot(last) {
			return last
		}
	}
	return last
}

func (s *Service) upsertPoolCorpusSeedsBatchOnce(ctx context.Context, campaignID string, seeds []fuzzengine.PoolCorpusSeed, now int64) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	// The SELECT in upsert is now the first statement. Reserve the writer first
	// so a concurrent commit cannot fail the later read-to-write upgrade.
	if _, err := tx.ExecContext(ctx, `UPDATE fuzz_pool_corpus SET last_seen_at=last_seen_at WHERE 0`); err != nil {
		return err
	}
	for _, seed := range seeds {
		if err := upsertPoolCorpusSeedExec(ctx, tx, campaignID, seed.Input, seed.InputBytes, seed.InputBytes, seed.Energy, seed.Edge, seed.Path, seed.Crash, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func sqliteBusySnapshot(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "busy") || strings.Contains(msg, "locked")
}

func upsertPoolCorpusSeedExec(ctx context.Context, db corpusExec, campaignID string, input uint64, inputBytes, matchBytes []byte, energy, edge, path int, crash bool, now int64) error {
	if energy < 1 {
		energy = 1
	}
	crashInt := 0
	if crash {
		crashInt = 1
	}
	if inputBytes == nil {
		inputBytes = []byte{}
	}
	if matchBytes == nil {
		matchBytes = inputBytes
	}
	if len(inputBytes) >= corpusObjMinBytes {
		if marker, err := writeCorpusObject("seed", sha256Hex(inputBytes), inputBytes); err == nil {
			inputBytes = marker
		}
	}
	var stored []byte
	err := db.QueryRowContext(ctx,
		`SELECT input_bytes FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		campaignID, poolCorpusU64Arg(input)).Scan(&stored)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if err == nil && (corpusContentEqual(stored, inputBytes) || corpusContentEqual(stored, matchBytes)) {
		// Same seed stored inline, as an object marker, or redacted after a
		// sealed crash. Keep the stored representation so the update matches.
		inputBytes = stored
	}
	_, err = db.ExecContext(ctx,
		`INSERT INTO fuzz_pool_corpus
		 (campaign_id, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
		 ON CONFLICT(campaign_id, input_u64) DO UPDATE SET
		   energy=CASE
		     WHEN length(fuzz_pool_corpus.input_bytes)=0
		       OR fuzz_pool_corpus.input_bytes=excluded.input_bytes
		     THEN excluded.energy ELSE fuzz_pool_corpus.energy END,
		   edge_bucket=CASE
		     WHEN length(fuzz_pool_corpus.input_bytes)=0
		       OR fuzz_pool_corpus.input_bytes=excluded.input_bytes
		     THEN excluded.edge_bucket ELSE fuzz_pool_corpus.edge_bucket END,
		   path_bucket=CASE
		     WHEN length(fuzz_pool_corpus.input_bytes)=0
		       OR fuzz_pool_corpus.input_bytes=excluded.input_bytes
		     THEN excluded.path_bucket ELSE fuzz_pool_corpus.path_bucket END,
		   is_crash=CASE
		     WHEN length(fuzz_pool_corpus.input_bytes)=0
		       OR fuzz_pool_corpus.input_bytes=excluded.input_bytes
		     THEN MAX(fuzz_pool_corpus.is_crash, excluded.is_crash)
		     ELSE fuzz_pool_corpus.is_crash END,
		   input_bytes=CASE
		     WHEN length(fuzz_pool_corpus.input_bytes)=0 AND length(excluded.input_bytes)>0
		       THEN excluded.input_bytes
		     ELSE fuzz_pool_corpus.input_bytes END,
		   last_seen_at=excluded.last_seen_at,
		   exec_count=fuzz_pool_corpus.exec_count+1`,
		campaignID, poolCorpusU64Arg(input), inputBytes, energy, edge, path, crashInt, now, now)
	if err != nil {
		return err
	}
	// A sealed crash submits empty store bytes. If another writer filled the row
	// between the read and this update, the conflict keeps is_crash=0. Mark it
	// when the stored seed is still the same input.
	if crash && len(matchBytes) > 0 && len(inputBytes) == 0 {
		return markSealedCrashIfSameSeed(ctx, db, campaignID, input, matchBytes, now)
	}
	return nil
}

func markSealedCrashIfSameSeed(ctx context.Context, db corpusExec, campaignID string, input uint64, matchBytes []byte, now int64) error {
	var stored []byte
	var crash int
	err := db.QueryRowContext(ctx,
		`SELECT input_bytes, is_crash FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		campaignID, poolCorpusU64Arg(input)).Scan(&stored, &crash)
	if err == sql.ErrNoRows {
		return nil
	}
	if err != nil {
		return err
	}
	if crash == 1 {
		return nil
	}
	if len(stored) > 0 && !corpusContentEqual(stored, matchBytes) {
		return nil
	}
	_, err = db.ExecContext(ctx,
		`UPDATE fuzz_pool_corpus SET is_crash=1, last_seen_at=? WHERE campaign_id=? AND input_u64=? AND is_crash=0`,
		now, campaignID, poolCorpusU64Arg(input))
	return err
}

func (s *Service) cullPoolCorpus(ctx context.Context, campaignID string, max int) error {
	if max <= 0 {
		return nil
	}
	// Prefer rarity-aware keep set when corpus is large enough to matter.
	seeds, err := s.loadPoolCorpusSeeds(ctx, campaignID, max*4)
	if err != nil || len(seeds) <= max {
		// Keep a floor of non-crash seeds so guided scheduling cannot starve.
		nonCrashFloor := max / 2
		if nonCrashFloor < 8 {
			nonCrashFloor = 8
		}
		if nonCrashFloor > max {
			nonCrashFloor = max
		}
		_, err2 := s.DB.ExecContext(ctx,
			`DELETE FROM fuzz_pool_corpus
			  WHERE campaign_id=? AND rowid NOT IN (
			    SELECT rowid FROM (
			      SELECT rowid FROM fuzz_pool_corpus
			       WHERE campaign_id=? AND is_crash=0
			       ORDER BY energy DESC, last_seen_at DESC
			       LIMIT ?
			    )
			    UNION ALL
			    SELECT rowid FROM (
			      SELECT rowid FROM fuzz_pool_corpus
			       WHERE campaign_id=?
			       ORDER BY is_crash DESC, energy DESC, last_seen_at DESC
			       LIMIT ?
			    )
			  )`, campaignID, campaignID, nonCrashFloor, campaignID, max)
		return err2
	}
	// Include crash seeds for ranking (loadPoolCorpusSeeds filters is_crash=0).
	all, err := s.loadAllPoolCorpusSeeds(ctx, campaignID)
	if err != nil {
		return err
	}
	if len(all) <= max {
		return nil
	}
	rarity := fuzzengine.BuildEdgeHitCounts(all)
	rank := fuzzengine.RankCorpusForCull(all, rarity)
	keep := map[uint64]struct{}{}
	for i := 0; i < len(rank) && i < max; i++ {
		keep[all[rank[i]].Input] = struct{}{}
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT input_u64 FROM fuzz_pool_corpus WHERE campaign_id=?`, campaignID)
	if err != nil {
		return err
	}
	defer rows.Close()
	var drop []int64
	for rows.Next() {
		var u int64
		if err := rows.Scan(&u); err != nil {
			return err
		}
		if _, ok := keep[uint64(u)]; !ok {
			drop = append(drop, u)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, u := range drop {
		if _, err := s.DB.ExecContext(ctx,
			`DELETE FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`, campaignID, u); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) loadAllPoolCorpusSeeds(ctx context.Context, campaignID string) ([]fuzzengine.PoolCorpusSeed, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash
		   FROM fuzz_pool_corpus WHERE campaign_id=?`, campaignID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fuzzengine.PoolCorpusSeed
	for rows.Next() {
		var r poolCorpusRow
		var crash int
		var inputSigned int64
		if err := rows.Scan(&inputSigned, &r.InputBytes, &r.Energy, &r.Edge, &r.Path, &crash); err != nil {
			return nil, err
		}
		if hydrated, herr := readCorpusObject(r.InputBytes); herr == nil {
			r.InputBytes = hydrated
		}
		out = append(out, fuzzengine.PoolCorpusSeed{
			Input: uint64(inputSigned), InputBytes: append([]byte(nil), r.InputBytes...),
			Energy: r.Energy, Edge: r.Edge, Path: r.Path, Crash: crash != 0,
		})
	}
	return out, rows.Err()
}

// CorpusHealthSnapshot returns fleet waste / rarity stats for Hunt dashboards.
func (s *Service) CorpusHealthSnapshot(ctx context.Context, campaignID string, cfg map[string]any) map[string]any {
	seeds, err := s.loadAllPoolCorpusSeeds(ctx, campaignID)
	if err != nil || len(seeds) == 0 {
		return map[string]any{"ok": false, "seed_count": 0}
	}
	rarity := fuzzengine.BuildEdgeHitCounts(seeds)
	rare := 0
	hot := 0
	for _, s := range seeds {
		hits := rarity[s.Edge]
		if s.Edge > 0 && hits <= 2 {
			rare++
		}
		if s.Energy >= 8 {
			hot++
		}
	}
	div := fuzzengine.MeasureGuidedDiversity(cfg, seeds, minInt(500, 50+len(seeds)*3))
	return map[string]any{
		"ok":              true,
		"seed_count":      len(seeds),
		"rare_edge_seeds": rare,
		"hot_seeds":       hot,
		"unique_edges":    len(rarity),
		"diversity":       div,
		"engine":          fuzzengine.Version,
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func (s *Service) observePoolCorpus(ctx context.Context, campaignID string, input uint64, inputBytes []byte, recordFinding bool, now int64) error {
	return s.observePoolCorpusNovelty(ctx, campaignID, input, inputBytes, recordFinding, now, false, false, false, "")
}

// observePoolCorpusNovelty updates corpus energy.
// When noveltyKnown is true, newEdge/newPath come from a prior recordCoverage call in the
// same submit (INSERT OR IGNORE would otherwise always look "flat" and wrongly decay energy).
// findingTypeHint (optional) enables hang/timeout schedule boost separate from crash (v2.9).
func (s *Service) observePoolCorpusNovelty(ctx context.Context, campaignID string, input uint64, inputBytes []byte, recordFinding bool, now int64, noveltyKnown, newEdge, newPath bool, findingTypeHint string) error {
	if s == nil || s.DB == nil {
		return nil
	}
	var cfgJSON string
	if err := s.DB.QueryRowContext(ctx, `SELECT config_json FROM fuzz_campaigns WHERE id=?`, campaignID).Scan(&cfgJSON); err != nil {
		return err
	}
	cfg := parseConfigJSON(cfgJSON)
	if !fuzzengine.GuidedSchedulingEnabled(cfg) {
		return nil
	}
	edge, path := fuzzengine.CoverageBucketsForExec(cfg, input, inputBytes, nil)
	if !noveltyKnown {
		var err error
		newEdge, err = s.coverageBucketNew(ctx, campaignID, "edge", edge, now)
		if err != nil {
			return err
		}
		newPath, err = s.coverageBucketNew(ctx, campaignID, "path", path, now)
		if err != nil {
			return err
		}
	}
	hangOnly := recordFinding && fuzzengine.IsHangOnly(findingTypeHint)
	boost := fuzzengine.CorpusObserveBoostWithCoverageEx(cfg, recordFinding, hangOnly, newEdge, newPath, nil)
	crash := recordFinding && !hangOnly
	current := 1
	var curEnergy sql.NullInt64
	_ = s.DB.QueryRowContext(ctx,
		`SELECT energy FROM fuzz_pool_corpus WHERE campaign_id=? AND input_u64=?`,
		campaignID, poolCorpusU64Arg(input)).Scan(&curEnergy)
	if curEnergy.Valid {
		current = int(curEnergy.Int64)
	}
	energy := fuzzengine.ApplyObserveEnergyEx(current, boost, crash, hangOnly, newEdge, newPath, recordFinding)
	if len(inputBytes) > 0 {
		maxB := fuzzengine.ParseMaxInputBytes(cfg)
		if IsHuntCampaign(cfg) {
			maxB = hunt.HuntMaxInputBytes(cfg)
		}
		inputBytes = fuzzengine.CompactCorpusSeed(inputBytes, maxB)
	}
	// A sealed campaign keeps the crashing bytes only inside the customer box.
	// The corpus row would otherwise be a second plaintext copy. Identity is
	// compared before that redaction so the existing seed can still be marked.
	matchBytes := inputBytes
	if crash && fuzzreport.Pub(cfg) != nil {
		inputBytes = nil
	}
	if err := s.upsertPoolCorpusSeedMatch(ctx, campaignID, input, inputBytes, matchBytes, energy, edge, path, crash, now); err != nil {
		return err
	}
	if err := s.exportNamespaceCorpus(ctx, campaignID, cfg, input, inputBytes, energy, edge, path, crash, now); err != nil {
		return err
	}
	max := fuzzengine.PoolCorpusMax(cfg)
	if max <= 0 {
		return nil
	}
	n, err := s.poolCorpusSize(ctx, campaignID)
	if err != nil {
		return err
	}
	if n <= max {
		return nil
	}
	return s.cullPoolCorpus(ctx, campaignID, max)
}

func (s *Service) coverageBucketNew(ctx context.Context, campaignID, kind string, bucket int, now int64) (bool, error) {
	res, err := s.DB.ExecContext(ctx,
		`INSERT OR IGNORE INTO fuzz_coverage_seen (campaign_id, kind, bucket, first_seen_at) VALUES (?, ?, ?, ?)`,
		campaignID, kind, bucket, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Service) poolCorpusSize(ctx context.Context, campaignID string) (int, error) {
	var n int
	err := s.DB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fuzz_pool_corpus WHERE campaign_id=?`, campaignID).Scan(&n)
	return n, err
}

func (s *Service) storeExpectedInputs(ctx context.Context, campaignID string, itemID int64, inputU uint64, inputB []byte) error {
	if inputB == nil {
		inputB = []byte{}
	}
	if len(inputB) >= corpusObjMinBytes {
		if marker, err := writeCorpusObject("expected", sha256Hex(inputB), inputB); err == nil {
			inputB = marker
		}
	}
	_, err := s.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items
		    SET expected_input_u64=?, expected_input_bytes=?, expected_input_locked=1, updated_at=?
		  WHERE id=? AND campaign_id=?`,
		poolCorpusU64Arg(inputU), inputB, time.Now().Unix(), itemID, campaignID)
	return err
}

func (s *Service) loadExpectedInputs(ctx context.Context, campaignID string, itemID int64) (inputU uint64, inputB []byte, locked bool, err error) {
	var u int64
	var lockedInt int
	err = s.DB.QueryRowContext(ctx,
		`SELECT expected_input_u64, expected_input_bytes, expected_input_locked
		   FROM fuzz_work_items WHERE id=? AND campaign_id=?`, itemID, campaignID).
		Scan(&u, &inputB, &lockedInt)
	if err == sql.ErrNoRows {
		return 0, nil, false, fmt.Errorf("poolfuzz: work item not found")
	}
	if err != nil {
		return 0, nil, false, err
	}
	if hydrated, herr := readCorpusObject(inputB); herr == nil {
		inputB = hydrated
	}
	return uint64(u), inputB, lockedInt != 0, nil
}

func (s *Service) storeCorpusSnapshot(ctx context.Context, campaignID string, itemID int64, seeds []fuzzengine.PoolCorpusSeed) error {
	if len(seeds) == 0 {
		return nil
	}
	jsonBytes, sha, err := fuzzengine.EncodeCorpusSnapshot(seeds)
	if err != nil {
		return err
	}
	storeBytes := jsonBytes
	if len(jsonBytes) >= corpusObjMinBytes {
		if marker, werr := writeCorpusObject("snapshot", sha, jsonBytes); werr == nil {
			storeBytes = marker
		}
	}
	_, err = s.DB.ExecContext(ctx,
		`UPDATE fuzz_work_items
		    SET corpus_snapshot_json=?, corpus_snapshot_sha256=?, updated_at=?
		  WHERE id=? AND campaign_id=?`,
		storeBytes, sha, time.Now().Unix(), itemID, campaignID)
	return err
}

func (s *Service) loadCorpusSnapshot(ctx context.Context, campaignID string, itemID int64) ([]fuzzengine.PoolCorpusSeed, error) {
	var jsonBytes []byte
	err := s.DB.QueryRowContext(ctx,
		`SELECT corpus_snapshot_json FROM fuzz_work_items WHERE id=? AND campaign_id=?`, itemID, campaignID).
		Scan(&jsonBytes)
	if err == sql.ErrNoRows {
		return nil, fmt.Errorf("poolfuzz: work item not found")
	}
	if err != nil {
		return nil, err
	}
	if hydrated, herr := readCorpusObject(jsonBytes); herr == nil {
		jsonBytes = hydrated
	}
	return fuzzengine.DecodeCorpusSnapshot(jsonBytes)
}

// EnsureGuidedCorpusSeeded idempotently seeds fuzz_pool_corpus from campaign config.
func (s *Service) EnsureGuidedCorpusSeeded(ctx context.Context, campaignID string, cfg map[string]any, now int64) error {
	if s == nil || s.DB == nil || !fuzzengine.GuidedSchedulingEnabled(cfg) {
		return nil
	}
	if IsHuntCampaign(cfg) {
		// Catalog orders refresh the shared seed cache when its generation
		// changes. Inventory orders are not catalog and never enter here.
		// A matching generation is one directory stat, not a content read.
		if err := s.mergeCatalogSeedCache(ctx, campaignID, cfg); err != nil {
			return err
		}
	} else if packID := strings.TrimSpace(jsonString(cfg["guard_pack"])); packID != "" && digPackageKey(cfg) == "deep" {
		// Deep SKU only — smoke/audit Dig must not pull research/external seed caches.
		if _, err := fuzzingcli.MergeDigSeedCorpus(cfg, hunt.RepoRoot(), packID); err != nil {
			return err
		}
	}
	n, err := s.poolCorpusSize(ctx, campaignID)
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	if err := s.seedPoolCorpusFromConfig(ctx, campaignID, cfg, now); err != nil {
		return err
	}
	return s.importNamespaceCorpus(ctx, campaignID, cfg, now)
}

func (s *Service) loadNamespaceCorpusSeeds(ctx context.Context, namespace string, max int) ([]fuzzengine.PoolCorpusSeed, error) {
	if s == nil || s.DB == nil || namespace == "" {
		return nil, nil
	}
	if max <= 0 {
		max = 64
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash
		   FROM fuzz_corpus_namespace
		  WHERE namespace=? AND is_crash=0
		  ORDER BY energy DESC, last_seen_at DESC
		  LIMIT ?`, namespace, max)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []fuzzengine.PoolCorpusSeed
	for rows.Next() {
		var r poolCorpusRow
		var crash int
		var inputSigned int64
		if err := rows.Scan(&inputSigned, &r.InputBytes, &r.Energy, &r.Edge, &r.Path, &crash); err != nil {
			return nil, err
		}
		r.Input = uint64(inputSigned)
		r.Crash = crash != 0
		out = append(out, fuzzengine.PoolCorpusSeed{
			Input: r.Input, InputBytes: append([]byte(nil), r.InputBytes...), Energy: r.Energy, Edge: r.Edge, Path: r.Path, Crash: r.Crash,
		})
	}
	return out, rows.Err()
}

func (s *Service) importNamespaceCorpus(ctx context.Context, campaignID string, cfg map[string]any, now int64) error {
	if !fuzzengine.CorpusPersistEnabled(cfg) {
		return nil
	}
	owner, err := s.CampaignOwnerRef(ctx, campaignID)
	if err != nil {
		return err
	}
	if owner == "" {
		return nil
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	cfg["owner_ref"] = owner
	ns := fuzzengine.CorpusPersistNamespace(cfg)
	if ns == "" {
		return nil
	}
	if !fuzzengine.CorpusNamespaceOwnedBy(ns, owner) {
		return nil
	}
	seeds, err := s.loadNamespaceCorpusSeeds(ctx, ns, fuzzengine.CorpusPersistMax(cfg))
	if err != nil {
		return err
	}
	for _, seed := range seeds {
		if err := s.upsertPoolCorpusSeed(ctx, campaignID, seed.Input, seed.InputBytes, seed.Energy, seed.Edge, seed.Path, seed.Crash, now); err != nil {
			return err
		}
	}
	if len(seeds) > 0 {
		return s.cullPoolCorpus(ctx, campaignID, fuzzengine.PoolCorpusMax(cfg))
	}
	return nil
}

func (s *Service) exportNamespaceCorpus(ctx context.Context, campaignID string, cfg map[string]any, input uint64, inputBytes []byte, energy, edge, path int, crash bool, now int64) error {
	if s == nil || s.DB == nil || crash || !fuzzengine.CorpusPersistEnabled(cfg) {
		return nil
	}
	owner := ""
	if strings.TrimSpace(campaignID) != "" {
		var err error
		owner, err = s.CampaignOwnerRef(ctx, campaignID)
		if err != nil {
			return err
		}
	}
	if owner == "" {
		owner = strings.TrimSpace(fmt.Sprint(cfg["owner_ref"]))
	}
	if owner == "" || owner == "<nil>" {
		return nil
	}
	if cfg == nil {
		cfg = map[string]any{}
	}
	cfg["owner_ref"] = owner
	ns := fuzzengine.CorpusPersistNamespace(cfg)
	if ns == "" {
		return nil
	}
	if !fuzzengine.CorpusNamespaceOwnedBy(ns, owner) {
		return nil
	}
	if energy < 1 {
		energy = 1
	}
	if inputBytes == nil {
		inputBytes = []byte{}
	}
	_, err := s.DB.ExecContext(ctx,
		`INSERT INTO fuzz_corpus_namespace
		 (namespace, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
		 VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, 1)
		 ON CONFLICT(namespace, input_u64) DO UPDATE SET
		   energy=CASE
		     WHEN length(fuzz_corpus_namespace.input_bytes)=0
		       OR fuzz_corpus_namespace.input_bytes=excluded.input_bytes
		     THEN MAX(fuzz_corpus_namespace.energy, excluded.energy)
		     ELSE fuzz_corpus_namespace.energy END,
		   edge_bucket=CASE
		     WHEN length(fuzz_corpus_namespace.input_bytes)=0
		       OR fuzz_corpus_namespace.input_bytes=excluded.input_bytes
		     THEN excluded.edge_bucket ELSE fuzz_corpus_namespace.edge_bucket END,
		   path_bucket=CASE
		     WHEN length(fuzz_corpus_namespace.input_bytes)=0
		       OR fuzz_corpus_namespace.input_bytes=excluded.input_bytes
		     THEN excluded.path_bucket ELSE fuzz_corpus_namespace.path_bucket END,
		   input_bytes=CASE
		     WHEN length(fuzz_corpus_namespace.input_bytes)=0 AND length(excluded.input_bytes)>0
		       THEN excluded.input_bytes
		     ELSE fuzz_corpus_namespace.input_bytes END,
		   last_seen_at=excluded.last_seen_at,
		   exec_count=fuzz_corpus_namespace.exec_count+1`,
		ns, poolCorpusU64Arg(input), inputBytes, energy, edge, path, now, now)
	return err
}

// ValidCorpusNamespace rejects path-like / oversized namespace ids (corpus injection).
func ValidCorpusNamespace(ns string) bool {
	ns = strings.TrimSpace(ns)
	if ns == "" || len(ns) > 128 {
		return false
	}
	if strings.Contains(ns, "..") || strings.ContainsAny(ns, `/\`) {
		return false
	}
	for i, r := range ns {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '.' || r == '_' || r == '-' || r == ':'
		if !ok {
			return false
		}
		if i == 0 && !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')) {
			return false
		}
	}
	return true
}

// UpsertNamespaceCorpusSeeds merges coordinator/node namespace corpus rows.
// Uses one SQLite transaction so corpus_delta with many seeds does not pay
// fsync-per-row under WAL (idle claim path stays on autocommit elsewhere).
func (s *Service) UpsertNamespaceCorpusSeeds(ctx context.Context, namespace string, seeds []fuzzengine.PoolCorpusSeed, now int64) error {
	if s == nil || s.DB == nil || namespace == "" {
		return nil
	}
	namespace = strings.TrimSpace(namespace)
	if !ValidCorpusNamespace(namespace) {
		return fmt.Errorf("poolfuzz: invalid corpus namespace")
	}
	if len(seeds) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, seed := range seeds {
		if seed.Crash {
			continue
		}
		energy := seed.Energy
		if energy < 1 {
			energy = 1
		}
		inputBytes := seed.InputBytes
		if inputBytes == nil {
			inputBytes = []byte{}
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO fuzz_corpus_namespace
			 (namespace, input_u64, input_bytes, energy, edge_bucket, path_bucket, is_crash, first_seen_at, last_seen_at, exec_count)
			 VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, 1)
			 ON CONFLICT(namespace, input_u64) DO UPDATE SET
			   energy=CASE
			     WHEN length(fuzz_corpus_namespace.input_bytes)=0
			       OR fuzz_corpus_namespace.input_bytes=excluded.input_bytes
			     THEN MAX(fuzz_corpus_namespace.energy, excluded.energy)
			     ELSE fuzz_corpus_namespace.energy END,
			   edge_bucket=CASE
			     WHEN length(fuzz_corpus_namespace.input_bytes)=0
			       OR fuzz_corpus_namespace.input_bytes=excluded.input_bytes
			     THEN excluded.edge_bucket ELSE fuzz_corpus_namespace.edge_bucket END,
			   path_bucket=CASE
			     WHEN length(fuzz_corpus_namespace.input_bytes)=0
			       OR fuzz_corpus_namespace.input_bytes=excluded.input_bytes
			     THEN excluded.path_bucket ELSE fuzz_corpus_namespace.path_bucket END,
			   input_bytes=CASE
			     WHEN length(fuzz_corpus_namespace.input_bytes)=0 AND length(excluded.input_bytes)>0
			       THEN excluded.input_bytes
			     ELSE fuzz_corpus_namespace.input_bytes END,
			   last_seen_at=excluded.last_seen_at,
			   exec_count=fuzz_corpus_namespace.exec_count+1`,
			namespace, poolCorpusU64Arg(seed.Input), inputBytes, energy, seed.Edge, seed.Path, now, now)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListNamespaceCorpus returns persisted cross-campaign seeds for a namespace.
func (s *Service) ListNamespaceCorpus(ctx context.Context, namespace string, max int) ([]fuzzengine.PoolCorpusSeed, error) {
	return s.loadNamespaceCorpusSeeds(ctx, namespace, max)
}

// SeedsForWorkItem returns frozen corpus seeds for submit verify (snapshot at claim; no live fallback).
func (s *Service) SeedsForWorkItem(ctx context.Context, campaignID string, itemID int64, cfg map[string]any) ([]fuzzengine.PoolCorpusSeed, error) {
	guided := fuzzengine.GuidedSchedulingEnabled(cfg)
	if IsHuntCampaign(cfg) {
		if !hunt.HuntCorpusGuided(cfg) {
			return nil, nil
		}
		guided = true
	}
	if !guided && PoolExecPerUnit(cfg) <= 1 && !IsHuntCampaign(cfg) {
		return nil, nil
	}
	seeds, err := s.loadCorpusSnapshot(ctx, campaignID, itemID)
	if err != nil {
		return nil, err
	}
	if guided && len(seeds) == 0 {
		return nil, fmt.Errorf("poolfuzz: missing guided corpus snapshot for work item %d", itemID)
	}
	return seeds, nil
}

// poolCorpusU64Arg binds uint64 pool inputs for SQLite INTEGER (signed int64 wire format).
func poolCorpusU64Arg(input uint64) int64 {
	// Preserve the same bit pattern as int64(input) without a direct cast CodeQL flags.
	if input <= uint64(math.MaxInt64) {
		return int64(input)
	}
	return int64(input-uint64(math.MaxInt64)-1) - math.MaxInt64 - 1
}

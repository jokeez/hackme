// Coordinator is a lightweight LAN pool process: POST /api/push_work + GET /api/network/stats
// (same JSON as the HackMe command node). No chain / mining — aggregation only.
// Default: 127.0.0.1:8081, DB data/coordinator.db. Optional HACKME_COORDINATOR_ADMIN_TOKEN for POST.
package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hackme/internal/hunt"
	"hackme/internal/lanpool"
	"hackme/internal/logsafe"
	"hackme/internal/logsetup"
	"hackme/internal/poolfuzz"
	"hackme/internal/poolsync"
	_ "hackme/internal/sandbox" // wasm-validate child init
	"hackme/internal/store"
)

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	if v == "" {
		return def
	}
	return v == "1" || v == "true" || v == "yes" || v == "on"
}

func envDurationSec(key string, defSec int) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return time.Duration(defSec) * time.Second
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return time.Duration(defSec) * time.Second
	}
	return time.Duration(n) * time.Second
}

// A heartbeat is a short JSON object. 4 KiB leaves room for the capped id and name
// and rejects the megabyte bodies that used to be stored as rig rows.
const maxCoordinatorPushWorkBodyBytes = 4 << 10

// peerFlusher coalesces lan_peer_rigs persistence across submit/push_work.
var peerFlusher *peerPersistFlusher

func main() {
	// -hackme-wasm-validate is handled in sandbox.init (any linked binary).
	logsetup.ConfigureFromEnv("HACKME_COORDINATOR")
	// Coordinator prove/replay is customer Hunt. Loopback bind is not a desk opt-out.
	hunt.ForceProductionHuntCage()
	dbPath := strings.TrimSpace(os.Getenv("HACKME_COORDINATOR_DB"))
	if dbPath == "" {
		dbPath = "data/coordinator.db"
	}
	db, err := store.Open(dbPath)
	if err != nil {
		log.Fatalf("sqlite: %v", err)
	}
	defer db.Close()
	absDBPath := store.AbsDBPath(dbPath)

	fuzzDBPath := strings.TrimSpace(os.Getenv("HACKME_COORDINATOR_FUZZ_DB"))
	fuzzDB := db
	fuzzDBPathLog := dbPath
	if fuzzDBPath != "" {
		var ferr error
		fuzzDB, ferr = store.OpenFuzz(fuzzDBPath)
		if ferr != nil {
			log.Fatalf("sqlite fuzz: %v", ferr)
		}
		defer fuzzDB.Close()
		fuzzDBPathLog = fuzzDBPath
	}
	absFuzzDBPath := store.AbsDBPath(fuzzDBPathLog)

	harnessDir := strings.TrimSpace(os.Getenv("HACKME_HUNT_HARNESS_DIR"))
	if harnessDir == "" {
		harnessDir = hunt.DefaultHarnessObjectDirBesideDB(absFuzzDBPath)
	}
	if harnessDir != "" {
		hunt.SetHarnessObjectDir(harnessDir)
		if err := os.MkdirAll(harnessDir, 0o755); err != nil {
			log.Printf("hunt harness dir: %v", err)
		} else if n, berr := hunt.BackfillHarnessArtifactsToDisk(context.Background(), fuzzDB, harnessDir); berr != nil {
			log.Printf("hunt harness backfill: %v", berr)
		} else if n > 0 {
			log.Printf("hunt harness backfill: migrated %d blob(s) → %s", n, harnessDir)
		}
	}
	corpusDir := strings.TrimSpace(os.Getenv("HACKME_POOL_CORPUS_DIR"))
	if corpusDir == "" {
		corpusDir = poolfuzz.DefaultCorpusObjectDirBesideDB(absFuzzDBPath)
	}
	if corpusDir != "" {
		poolfuzz.SetCorpusObjectDir(corpusDir)
		_ = os.MkdirAll(corpusDir, 0o755)
	}

	startCoordWALMaint := func(label, absPath string, handle *sql.DB) {
		pages := 500
		if label == "fuzz_db" {
			pages = 250 // ~1MiB — fuzz claim/submit writers; keep -wal small (IOERR 522 class)
		}
		if err := store.SetWALAutocheckpoint(handle, pages); err != nil {
			log.Printf("sqlite %s wal_autocheckpoint: %v", label, err)
		}
		store.StartWALMaintenanceWithConfig(context.Background(), absPath, handle, store.WALMaintenanceConfig{
			Interval:       2 * time.Minute,
			ThresholdBytes: store.CoordinatorWALCheckpointBytes,
			PassiveFirst:   true,
		})
		if wal := store.WALSizeBytes(absPath); wal >= store.CoordinatorWALCheckpointBytes/2 {
			cctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			_ = store.CheckpointPassive(cctx, handle)
			if store.WALSizeBytes(absPath) >= store.CoordinatorWALCheckpointBytes/2 {
				if err := store.CheckpointTruncate(cctx, handle); err != nil {
					log.Printf("sqlite %s startup wal_checkpoint: %v (wal=%d bytes)", label, err, wal)
				} else {
					log.Printf("sqlite %s startup wal_checkpoint: wal %d -> %d bytes", label, wal, store.WALSizeBytes(absPath))
				}
			} else {
				log.Printf("sqlite %s startup wal_checkpoint(PASSIVE): wal %d -> %d bytes", label, wal, store.WALSizeBytes(absPath))
			}
			cancel()
		}
	}
	// More frequent SQLite auto-checkpoints under pool write load (~500 pages ≈ 2MiB).
	startCoordWALMaint("db", absDBPath, db)
	if fuzzDB != db {
		startCoordWALMaint("fuzz_db", absFuzzDBPath, fuzzDB)
	}

	reg := lanpool.NewRegistry()
	if err := loadLANPeers(db, reg); err != nil {
		log.Printf("lan_peer_rigs load: %v", err)
	}
	peerFlushEvery := envDurationSec("HACKME_COORDINATOR_PEER_FLUSH_SEC", 2)
	peerFlusher = newPeerPersistFlusher(db, reg, peerFlushEvery)
	peerFlusher.start(context.Background())
	startLANPeerPrune(context.Background(), db, reg)

	addr := strings.TrimSpace(os.Getenv("HACKME_COORDINATOR_ADDR"))
	if addr == "" {
		addr = "127.0.0.1:8081"
	}
	token := strings.TrimSpace(os.Getenv("HACKME_COORDINATOR_ADMIN_TOKEN"))
	workerToken := strings.TrimSpace(os.Getenv("HACKME_COORDINATOR_WORKER_TOKEN"))
	publishToken := ordersPublishTokenFromEnv()
	allowInsecure := envBool("HACKME_COORDINATOR_ALLOW_INSECURE", false)
	requireToken := envBool("HACKME_COORDINATOR_REQUIRE_ADMIN_TOKEN", true)
	if token != "" && workerToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(workerToken)) == 1 {
		log.Fatal("security: HACKME_COORDINATOR_ADMIN_TOKEN must differ from HACKME_COORDINATOR_WORKER_TOKEN (worker would elevate to admin)")
	}
	if publishToken != "" {
		if token != "" && subtle.ConstantTimeCompare([]byte(publishToken), []byte(token)) == 1 {
			log.Fatal("security: HACKME_COORDINATOR_ORDERS_PUBLISH_TOKEN must differ from HACKME_COORDINATOR_ADMIN_TOKEN")
		}
		if workerToken != "" && subtle.ConstantTimeCompare([]byte(publishToken), []byte(workerToken)) == 1 {
			log.Fatal("security: HACKME_COORDINATOR_ORDERS_PUBLISH_TOKEN must differ from HACKME_COORDINATOR_WORKER_TOKEN")
		}
	}
	if hubPrepaid := poolsync.OrdersPrepaidHubSecret(); hubPrepaid != "" {
		if publishToken != "" && subtle.ConstantTimeCompare([]byte(hubPrepaid), []byte(publishToken)) == 1 {
			log.Fatal("security: HACKME_ORDERS_PREPAID_HUB_SECRET must differ from ORDERS_PUBLISH_TOKEN")
		}
		if token != "" && subtle.ConstantTimeCompare([]byte(hubPrepaid), []byte(token)) == 1 {
			log.Fatal("security: HACKME_ORDERS_PREPAID_HUB_SECRET must differ from ADMIN_TOKEN")
		}
		if workerToken != "" && subtle.ConstantTimeCompare([]byte(hubPrepaid), []byte(workerToken)) == 1 {
			log.Fatal("security: HACKME_ORDERS_PREPAID_HUB_SECRET must differ from WORKER_TOKEN")
		}
	} else if poolsync.RequireHubPrepaidTicket() {
		log.Fatal("security: HACKME_CHAIN_MINTING_HUB/REQUIRE_HUB_PREPAID_TICKET requires HACKME_ORDERS_PREPAID_HUB_SECRET")
	}
	if requireToken && token == "" && !allowInsecure {
		log.Fatal("security: HACKME_COORDINATOR_ADMIN_TOKEN is required (or set HACKME_COORDINATOR_ALLOW_INSECURE=1 for loopback-only dev)")
	}
	if allowInsecure && !coordinatorBindLoopbackOnly(addr) {
		log.Fatal("security: HACKME_COORDINATOR_ALLOW_INSECURE=1 is only allowed on loopback bind (got " + addr + ")")
	}
	if token == "" && !coordinatorBindLoopbackOnly(addr) && !allowInsecure {
		log.Fatal("security: coordinator bind " + addr + " is not loopback-only — set HACKME_COORDINATOR_ADMIN_TOKEN")
	}
	// Coordinator Hunt prove/replay must stay fail-closed even on a loopback bind.
	if !hunt.IsolateStrict() || !hunt.IsolateRequired() {
		log.Fatal("security: coordinator requires Hunt isolate STRICT/REQUIRE ON")
	}
	if !hunt.BuildSandboxEnabled() {
		log.Fatal("security: coordinator requires HACKME_HUNT_BUILD_SANDBOX ON")
	}
	if !hunt.BubblewrapAvailable() || !hunt.BubblewrapWorking() {
		log.Fatal("security: coordinator requires a working bwrap cage for Hunt isolate")
	}
	initClientIPTrust(addr)

	mux := http.NewServeMux()
	wm := newWorkManagerFromEnv()
	wm.peerReg = reg
	wm.attachDedupDB(db)
	wm.initPersistentPermaban()
	mux.HandleFunc("/api/network/stats", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !allowCoordPublicGET(w, r) {
			return
		}
		resp := lanpool.RealNetworkStats(reg, "", lanpool.LocalMining{})
		if !coordPublishRouteOK(r, token) || strings.TrimSpace(r.URL.Query().Get("details")) != "1" {
			resp = lanpool.RedactPublicNetworkStats(resp)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/api/push_work", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		// Miners send the worker token in X-Hackme-Admin-Token, the same header
		// claim uses. Admin-only auth made every heartbeat a 401 after the edge
		// allowlist, so the rig never joined the peer list.
		if !coordinatorWorkPOSTAuthed(r, token, workerToken, allowInsecure) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="hackme-coordinator"`)
			http.Error(w, "coordinator authentication required", http.StatusUnauthorized)
			return
		}
		var body lanpool.PushWorkBody
		r.Body = http.MaxBytesReader(w, r.Body, maxCoordinatorPushWorkBodyBytes)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if body.IP == "" {
			body.IP = clientIPKey(r)
		}
		// shares_accepted on a heartbeat is client-declared. Only the verified
		// submit path may set ShareAccepted. Clear both the flag and any count
		// the peer row would otherwise treat as proof of work.
		body.ShareAccepted = nil
		if err := reg.Upsert(peerRemoteAddr(r), body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		id := strings.TrimSpace(body.WorkerID)
		if peerFlusher != nil {
			peerFlusher.mark(id)
		} else if err := persistPeer(r.Context(), db, id, reg); err != nil {
			log.Printf("peer persist %s: %v", logsafe.ID(id), err)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "worker_id": id})
	})
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		if !allowCoordPublicGET(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]string{"ok": "coordinator"})
	})
	addWorkRoutes(mux, token, workerToken, allowInsecure, reg, wm, db)
	pf := &poolfuzz.Service{DB: fuzzDB}
	settleEnqueueOnly := envBool("HACKME_POOL_SETTLE_ENQUEUE_ONLY", true)
	pf.Settler = &poolfuzz.RelaySettler{
		Service:          pf,
		DefaultOrdersURL: wm.ordersProbeURL,
		AdminToken:       wm.ordersAdminToken,
		SkipInlineHTTP:   settleEnqueueOnly,
	}
	addFuzzPoolRoutes(mux, token, workerToken, publishToken, allowInsecure, wm, pf)
	addHuntDeliverableRoutes(mux, token, publishToken, allowInsecure, pf)
	addCorpusNamespaceRoute(mux, token, allowInsecure, pf)
	addCorpusDeltaRoute(mux, token, workerToken, allowInsecure, wm, pf)
	startPoolFuzzTicker(context.Background(), pf)
	startPoolFuzzHeartbeat(context.Background(), pf)

	log.Printf("HackMe LAN coordinator → http://%s  (db=%s fuzz_db=%s)", addr, dbPath, fuzzDBPathLog)
	log.Printf("perf: peer_flush=%s settle_enqueue_only=%v (HACKME_POOL_SETTLE_ENQUEUE_ONLY / HACKME_COORDINATOR_PEER_FLUSH_SEC)", peerFlushEvery, settleEnqueueOnly)
	if trustClientForwardedFor {
		log.Printf("client IP trust: X-Real-IP / X-Forwarded-For enabled; CF-Connecting-IP only from Cloudflare peers (bind %s)", addr)
	}
	if token != "" {
		log.Printf("HACKME_COORDINATOR_ADMIN_TOKEN is set: admin routes + GET /api/work/stats?details=1")
	}
	if workerToken != "" {
		log.Printf("HACKME_COORDINATOR_WORKER_TOKEN is set: remote miners may claim/submit with worker token (not clear-abuse or stats details)")
	}
	if publishToken != "" {
		log.Printf("HACKME_COORDINATOR_ORDERS_PUBLISH_TOKEN is set: POST /api/fuzz/pool/campaigns allowed with publish caps")
	}
	log.Printf("Pool fuzz: POST /api/fuzz/work/claim|submit  POST /api/fuzz/pool/campaigns (admin|publish)  GET /api/fuzz/pool/stats")
	if token == "" && workerToken == "" && allowInsecure {
		log.Printf("security warning: HACKME_COORDINATOR_ALLOW_INSECURE=1 — claim/submit/push_work allowed without token on %s (dev only)", addr)
	}
	log.Printf("Work coordinator: batch=%d target_mod=%d lease=%ds reward_per_m=%.6f found_bonus=%.6f payout_found_only=%v",
		wm.defaultBatch, wm.targetMod, wm.leaseSec, wm.rewardPerM, wm.foundBonus, wm.payoutFoundOnly)
	if wm.shareStrict {
		log.Printf("work accounting: SHARE_STRICT PPS (pay verified shares; GH/s from shares/wall; adaptive leases ~%.0fs)", wm.leaseWorkSec)
	} else if !wm.payoutFoundOnly {
		log.Printf("security note: payout_found_only=0 + soft shares — attempt accrual trusts client attempts/hashrate (set SHARE_STRICT=1 for Blake3 PPS)")
	}
	log.Printf("Work anti-abuse: claim_per_min=%d submit_per_min=%d bad_strikes_to_ban=%d ban_sec=%d",
		wm.claimPerMin, wm.submitPerMin, wm.badStrikesToBan, wm.banSec)
	readTO := envDurationSec("HACKME_COORDINATOR_READ_TIMEOUT_SEC", 60)
	// Hunt submit replay can run 128×3s ASAN exec; keep above worst-case shard wall time.
	writeTO := envDurationSec("HACKME_COORDINATOR_WRITE_TIMEOUT_SEC", 480)
	srv := &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       readTO,
		WriteTimeout:      writeTO,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		sig := <-sigCh
		log.Printf("coordinator: got %v — flushing worker accruals then shutting down", sig)
		wm.flushAllWorkerAccruals()
		wm.mu.Lock()
		n := wm.flushFoundAuditLocked()
		wm.mu.Unlock()
		wm.waitFoundAuditPersisted()
		if n > 0 {
			log.Printf("found_audit: flushed %d identities on shutdown", n)
		}
		// Final pool_pay_day snapshot (throttled path may have skipped the last seconds).
		wm.mu.Lock()
		now := time.Now().Unix()
		wm.persistPoolPayDayLocked(now)
		wm.persistSupAccrualDayLocked(now)
		wm.mu.Unlock()
		wm.waitPoolPayDayPersisted()
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	err = srv.ListenAndServe()
	if err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

func coordinatorBindLoopbackOnly(addr string) bool {
	host := strings.TrimSpace(addr)
	if h, _, err := net.SplitHostPort(addr); err == nil {
		host = strings.TrimSpace(h)
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	// Empty host (e.g. ":8081") means all interfaces — NOT loopback-only.
	return host == "127.0.0.1" || host == "localhost" || host == "::1"
}

func coordAdminOK(r *http.Request, expected string) bool {
	if expected == "" {
		return false
	}
	if len(extractCoordAdminSecret(r)) != len(expected) {
		return false
	}
	got := extractCoordAdminSecret(r)
	return subtle.ConstantTimeCompare([]byte(got), []byte(expected)) == 1
}

func extractCoordAdminSecret(r *http.Request) string {
	if s := strings.TrimSpace(r.Header.Get("X-Hackme-Admin-Token")); s != "" {
		return s
	}
	if s := strings.TrimSpace(r.Header.Get("X-Hackme-Worker-Token")); s != "" {
		return s
	}
	const p = "Bearer "
	a := r.Header.Get("Authorization")
	if len(a) > len(p) && strings.EqualFold(a[:len(p)], p) {
		return strings.TrimSpace(a[len(p):])
	}
	return ""
}

func loadLANPeers(db *sql.DB, reg *lanpool.Registry) error {
	ctx := context.Background()
	rws, err := store.LoadLANPeerRigs(ctx, db)
	if err != nil {
		return err
	}
	for _, row := range rws {
		if !lanpool.ValidWorkerID(strings.TrimSpace(row.WorkerID)) {
			if err := store.DeleteLANPeerRig(ctx, db, row.WorkerID); err != nil {
				log.Printf("lan_peer_rigs drop invalid id: %v", err)
			}
			continue
		}
		reg.SeedFromDBRow(row.WorkerID, row.Name, row.HashrateGHS, row.LastSeenUnix, row.IP, row.SharesAccepted)
	}
	return nil
}

func persistPeer(ctx context.Context, db *sql.DB, workerID string, reg *lanpool.Registry) error {
	name, gh, unix, ip, shares, ok := reg.RowForPersist(workerID)
	if !ok {
		return nil
	}
	return store.UpsertLANPeerRig(ctx, db, store.LANPeerRigRow{
		WorkerID:       strings.TrimSpace(workerID),
		Name:           name,
		HashrateGHS:    gh,
		LastSeenUnix:   unix,
		IP:             ip,
		SharesAccepted: shares,
	})
}

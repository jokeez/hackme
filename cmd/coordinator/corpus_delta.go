package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"

	"hackme/internal/fuzzengine"
	"hackme/internal/poolfuzz"
)

// corpusPublicReason maps store failures to a short client reason. Raw SQL and
// wrapped database text stay off corpus snapshot, catalog, and corpus_delta responses.
func corpusPublicReason(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "active lease"):
		if strings.Contains(msg, "corpus snapshot") {
			return "corpus snapshot requires active lease"
		}
		// Workers treat "requires active lease" as a lost lease and stop retrying.
		return "requires active lease"
	case strings.Contains(msg, "worker_id"):
		return "worker_id, campaign_id, item_id required"
	case strings.Contains(msg, "not found"):
		return "work item not found"
	default:
		return "corpus request failed"
	}
}

// corpusDeltaDecodeClass names a JSON decode failure without echoing request bytes.
// encoding/json can put an out-of-range numeric literal into the error text.
func corpusDeltaDecodeClass(err error) string {
	var syn *json.SyntaxError
	if errors.As(err, &syn) {
		return "syntax"
	}
	var typ *json.UnmarshalTypeError
	if errors.As(err, &typ) {
		return "type"
	}
	return "decode"
}

type corpusPoPFields struct {
	MinerPubKey   string `json:"miner_pubkey"`
	MinerPubKeyEd string `json:"miner_pubkey_ed25519"`
	MinerAddress  string `json:"miner_address"`
	MinerSig      string `json:"miner_sig"`
	MinerSigAlg   string `json:"miner_sig_alg"`
	CorpusNonce   uint64 `json:"corpus_nonce"`
}

func writeCorpusJSON(w http.ResponseWriter, code int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// requireCorpusPoP verifies hybrid proof-of-possession before any lease lookup.
// Unsigned token+worker_id requests must not learn whether a lease is active.
// The coordinator admin token may skip PoP. The public worker token must not:
// coordPublishRouteOK reads only X-Hackme-Admin-Token / Bearer, and the skip
// compares against the admin secret, not HACKME_COORDINATOR_WORKER_TOKEN.
func requireCorpusPoP(w http.ResponseWriter, r *http.Request, adminToken string, wm *workManager, workerID, campaignID string, itemID int64, route string, payload any, pop corpusPoPFields) (payout, nonceAddr string, nonce uint64, ok bool) {
	if adminToken != "" && coordPublishRouteOK(r, adminToken) {
		return "", "", 0, true
	}
	if wm == nil {
		writeCorpusJSON(w, http.StatusForbidden, map[string]any{"ok": false, "reason": "signature_required"})
		return "", "", 0, false
	}
	pub := strings.TrimSpace(pop.MinerPubKey)
	if pub == "" {
		pub = strings.TrimSpace(pop.MinerPubKeyEd)
	}
	if okID, reasonID := wm.checkReleaseMinerIdentity(workerID, pub, pop.MinerAddress); !okID {
		writeCorpusJSON(w, http.StatusForbidden, map[string]any{"ok": false, "reason": reasonID})
		return "", "", 0, false
	}
	signBody := poolfuzz.CanonicalCorpusBytes(poolfuzz.CorpusSignPayload{
		Route: route, WorkerID: workerID, CampaignID: strings.TrimSpace(campaignID), ItemID: itemID,
		CorpusNonce: pop.CorpusNonce, PayloadSHA256: poolfuzz.CorpusPayloadSHA256(payload),
	})
	okSig, reasonSig, payoutAddr := wm.validateFuzzCorpusSignature(fuzzSubmitAuth{
		WorkerID: workerID, MinerAddress: pop.MinerAddress, MinerPubKey: pub,
		MinerSig: pop.MinerSig, MinerSigAlg: pop.MinerSigAlg, SubmitNonce: pop.CorpusNonce,
	}, signBody)
	if !okSig {
		wm.recordDrop("corpus_" + reasonSig)
		writeCorpusJSON(w, http.StatusForbidden, map[string]any{"ok": false, "reason": reasonSig})
		return "", "", 0, false
	}
	if payoutAddr != "" {
		if locked := strings.TrimSpace(wm.lockedPayoutAddress(workerID)); locked != "" && !payoutLockCompatible(pub, locked, payoutAddr) {
			writeCorpusJSON(w, http.StatusForbidden, map[string]any{"ok": false, "reason": "payout_locked"})
			return "", "", 0, false
		}
	}
	nonceAddr, _ = deriveAddressFromPubHex(pub)
	return payoutAddr, nonceAddr, pop.CorpusNonce, true
}

// addCorpusDeltaRoute registers POST /api/fuzz/work/corpus_delta (worker-authed, lease-bound).
func addCorpusDeltaRoute(mux *http.ServeMux, adminToken, workerToken string, allowInsecure bool, wm *workManager, pf *poolfuzz.Service) {
	if pf == nil {
		return
	}
	mux.HandleFunc("/api/fuzz/work/corpus_delta", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !coordinatorWorkPOSTAuthed(r, adminToken, workerToken, allowInsecure) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="hackme-coordinator"`)
			http.Error(w, "coordinator authentication required", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, poolfuzz.MaxCorpusDeltaBodyBytes)
		var req struct {
			WorkerID      string `json:"worker_id"`
			CampaignID    string `json:"campaign_id"`
			ItemID        int64  `json:"item_id"`
			Namespace     string `json:"namespace"`
			HuntEngine    string `json:"hunt_engine"`
			EngineVersion string `json:"engine_version"`
			Seeds         []struct {
				InputU64   uint64 `json:"input_u64"`
				InputBytes string `json:"input_bytes"`
				Energy     int    `json:"energy"`
				Edge       int    `json:"edge"`
				Path       int    `json:"path"`
			} `json:"seeds"`
			Crashes []string `json:"crashes"` // base64 crash artifacts
			corpusPoPFields
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			// Do not log the body: corpus_delta carries seed bytes. Content-Length and
			// the decode class are enough to separate overflow, truncation, and bad JSON.
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				log.Printf("corpus_delta reject reason=body_too_large content_length=%d limit=%d", r.ContentLength, poolfuzz.MaxCorpusDeltaBodyBytes)
				http.Error(w, "corpus_delta_too_large", http.StatusRequestEntityTooLarge)
				return
			}
			log.Printf("corpus_delta reject reason=invalid_json content_length=%d class=%s", r.ContentLength, corpusDeltaDecodeClass(err))
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		workerID := strings.TrimSpace(req.WorkerID)
		if !validCoordinatorWorkerID(workerID) {
			http.Error(w, "invalid worker_id", http.StatusBadRequest)
			return
		}
		popSeeds := make([]poolfuzz.CorpusDeltaSeedSign, 0, len(req.Seeds))
		for _, s := range req.Seeds {
			popSeeds = append(popSeeds, poolfuzz.CorpusDeltaSeedSign{
				InputU64: s.InputU64, InputBytes: s.InputBytes, Energy: s.Energy, Edge: s.Edge, Path: s.Path,
			})
		}
		popCrashes := req.Crashes
		if popCrashes == nil {
			popCrashes = []string{}
		}
		popPayload := poolfuzz.CorpusDeltaSignBody{
			Namespace: strings.TrimSpace(req.Namespace), HuntEngine: strings.TrimSpace(req.HuntEngine), EngineVersion: strings.TrimSpace(req.EngineVersion),
			Seeds: popSeeds, Crashes: popCrashes,
		}
		payout, nonceAddr, nonce, popOK := requireCorpusPoP(w, r, adminToken, wm, workerID, req.CampaignID, req.ItemID, "corpus_delta", popPayload, req.corpusPoPFields)
		if !popOK {
			return
		}
		if wm != nil && !wm.workerLeaseCallerOK(workerID, clientIPKey(r)) {
			writeCorpusJSON(w, http.StatusForbidden, map[string]any{"ok": false, "reason": "lease_caller_mismatch"})
			return
		}
		// Payout is the hybrid-signed claim lock, never an unsigned request field.
		boundMiner := strings.TrimSpace(payout)
		if boundMiner == "" && wm != nil {
			boundMiner = strings.TrimSpace(wm.lockedPayoutAddress(workerID))
		}
		seeds := make([]fuzzengine.PoolCorpusSeed, 0, len(req.Seeds))
		for _, s := range req.Seeds {
			var b []byte
			if strings.TrimSpace(s.InputBytes) != "" {
				var err error
				b, err = base64.StdEncoding.DecodeString(strings.TrimSpace(s.InputBytes))
				if err != nil {
					http.Error(w, "invalid input_bytes", http.StatusBadRequest)
					return
				}
			}
			seeds = append(seeds, fuzzengine.PoolCorpusSeed{
				Input: s.InputU64, InputBytes: b, Energy: s.Energy, Edge: s.Edge, Path: s.Path,
			})
		}
		crashes := make([][]byte, 0, len(req.Crashes))
		for _, c := range req.Crashes {
			b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(c))
			if err != nil {
				http.Error(w, "invalid crash bytes", http.StatusBadRequest)
				return
			}
			crashes = append(crashes, b)
		}
		out, err := pf.AcceptResearchCorpusDelta(r.Context(), poolfuzz.ResearchCorpusDeltaRequest{
			WorkerID:      workerID,
			CampaignID:    strings.TrimSpace(req.CampaignID),
			ItemID:        req.ItemID,
			Namespace:     strings.TrimSpace(req.Namespace),
			MinerAddr:     boundMiner,
			HuntEngine:    strings.TrimSpace(req.HuntEngine),
			EngineVersion: strings.TrimSpace(req.EngineVersion),
			Seeds:         seeds,
			Crashes:       crashes,
		})
		if err != nil {
			reason := corpusPublicReason(err)
			code := http.StatusBadRequest
			if strings.Contains(err.Error(), "authentication") {
				code = http.StatusUnauthorized
			} else if strings.Contains(reason, "active lease") {
				code = http.StatusForbidden
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "reason": reason})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":                true,
			"namespace":         out.Namespace,
			"seeds_accepted":    out.SeedsAccepted,
			"crashes_replay_ok": out.CrashesReplayOK,
			"crashes_rejected":  out.CrashesRejected,
			"findings":          out.Findings,
		})
		if wm != nil {
			wm.commitFuzzCorpusNonce(nonceAddr, nonce)
		}
	})
	// Live pull while a catalog lease is still running. Same auth and lease
	// check as corpus_delta. Inventory orders get an empty unchanged body.
	mux.HandleFunc("/api/fuzz/work/catalog_seeds", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !coordinatorWorkPOSTAuthed(r, adminToken, workerToken, allowInsecure) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="hackme-coordinator"`)
			http.Error(w, "coordinator authentication required", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxCoordinatorJSONBodyBytes)
		var req struct {
			WorkerID   string `json:"worker_id"`
			CampaignID string `json:"campaign_id"`
			ItemID     int64  `json:"item_id"`
			HaveGen    string `json:"have_gen"`
			InputN     uint64 `json:"input_n"`
			corpusPoPFields
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		workerID := strings.TrimSpace(req.WorkerID)
		if !validCoordinatorWorkerID(workerID) {
			http.Error(w, "invalid worker_id", http.StatusBadRequest)
			return
		}
		_, nonceAddr, nonce, popOK := requireCorpusPoP(w, r, adminToken, wm, workerID, req.CampaignID, req.ItemID, "catalog_seeds", poolfuzz.CatalogSeedsSignBody{
			HaveGen: req.HaveGen, InputN: req.InputN,
		}, req.corpusPoPFields)
		if !popOK {
			return
		}
		if wm != nil && !wm.workerLeaseCallerOK(workerID, clientIPKey(r)) {
			writeCorpusJSON(w, http.StatusForbidden, map[string]any{"ok": false, "reason": "lease_caller_mismatch"})
			return
		}
		gen, seeds, unchanged, err := pf.CatalogLeaseSeedWindow(r.Context(), workerID, strings.TrimSpace(req.CampaignID), req.ItemID, req.HaveGen, req.InputN)
		if err != nil {
			reason := corpusPublicReason(err)
			code := http.StatusBadRequest
			if strings.Contains(reason, "active lease") {
				code = http.StatusForbidden
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "reason": reason})
			return
		}
		outSeeds := make([]string, 0, len(seeds))
		for _, b := range seeds {
			if len(b) == 0 {
				continue
			}
			outSeeds = append(outSeeds, base64.StdEncoding.EncodeToString(b))
			if len(outSeeds) >= 96 {
				break
			}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":         true,
			"unchanged":  unchanged,
			"generation": gen,
			"seeds":      outSeeds,
		})
		if wm != nil {
			wm.commitFuzzCorpusNonce(nonceAddr, nonce)
		}
	})
	// Mid-wall share. Same auth and lease check as catalog_seeds. The handler
	// only exports bytes into the catalog cache; it does not build or prove.
	mux.HandleFunc("/api/fuzz/work/catalog_publish", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !coordinatorWorkPOSTAuthed(r, adminToken, workerToken, allowInsecure) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="hackme-coordinator"`)
			http.Error(w, "coordinator authentication required", http.StatusUnauthorized)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxCoordinatorJSONBodyBytes)
		var req struct {
			WorkerID   string `json:"worker_id"`
			CampaignID string `json:"campaign_id"`
			ItemID     int64  `json:"item_id"`
			Seeds      []struct {
				InputBytes string `json:"input_bytes"`
			} `json:"seeds"`
			corpusPoPFields
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		workerID := strings.TrimSpace(req.WorkerID)
		if !validCoordinatorWorkerID(workerID) {
			http.Error(w, "invalid worker_id", http.StatusBadRequest)
			return
		}
		popSeeds := make([]poolfuzz.CatalogPublishSeedSign, 0, len(req.Seeds))
		for _, s := range req.Seeds {
			popSeeds = append(popSeeds, poolfuzz.CatalogPublishSeedSign{InputBytes: s.InputBytes})
		}
		_, nonceAddr, nonce, popOK := requireCorpusPoP(w, r, adminToken, wm, workerID, req.CampaignID, req.ItemID, "catalog_publish", poolfuzz.CatalogPublishSignBody{
			Seeds: popSeeds,
		}, req.corpusPoPFields)
		if !popOK {
			return
		}
		if wm != nil && !wm.workerLeaseCallerOK(workerID, clientIPKey(r)) {
			writeCorpusJSON(w, http.StatusForbidden, map[string]any{"ok": false, "reason": "lease_caller_mismatch"})
			return
		}
		seeds := make([]fuzzengine.PoolCorpusSeed, 0, len(req.Seeds))
		for _, s := range req.Seeds {
			raw := strings.TrimSpace(s.InputBytes)
			if raw == "" {
				continue
			}
			b, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				http.Error(w, "invalid input_bytes", http.StatusBadRequest)
				return
			}
			seeds = append(seeds, fuzzengine.PoolCorpusSeed{InputBytes: b})
		}
		st, err := pf.AccountCatalogLeaseSeeds(r.Context(), workerID, strings.TrimSpace(req.CampaignID), req.ItemID, seeds)
		if err != nil {
			reason := corpusPublicReason(err)
			code := http.StatusBadRequest
			if strings.Contains(reason, "active lease") {
				code = http.StatusForbidden
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "reason": reason})
			return
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":        true,
			"written":   st.Written,
			"received":  st.Received,
			"duplicate": st.Duplicate,
			"skipped":   st.Skipped,
			"capped":    st.Capped,
		})
		if wm != nil {
			wm.commitFuzzCorpusNonce(nonceAddr, nonce)
		}
	})
}

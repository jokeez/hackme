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
		if wm != nil && !wm.workerLeaseCallerOK(workerID, clientIPKey(r)) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "reason": "lease_caller_mismatch"})
			return
		}
		// SECURITY: the finding/bounty payout address is the one cryptographically
		// locked to this worker at its signed claim — never req.miner_address. The
		// route is authed only by the shared public worker token, and worker_id is
		// public; without this bind a token holder could post a crash under another
		// worker's id (requireResearchLease passes) and redirect its bounty to any
		// address. Submit resolves the miner from the hybrid signature; corpus_delta
		// has no signature, so it resolves from the locked payout instead.
		boundMiner := strings.TrimSpace(wm.lockedPayoutAddress(workerID))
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
		if wm != nil && !wm.workerLeaseCallerOK(workerID, clientIPKey(r)) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "reason": "lease_caller_mismatch"})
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
		if wm != nil && !wm.workerLeaseCallerOK(workerID, clientIPKey(r)) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "reason": "lease_caller_mismatch"})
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
	})
}

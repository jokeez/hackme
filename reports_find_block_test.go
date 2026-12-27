package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/store"
)

func TestReportsBlocksQueryFindsTaskAcrossChain(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "q.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := chain.New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}
	genesis, ok, err := svc.GetBlockSummaryByIndex(ctx, 0)
	if err != nil || !ok {
		t.Fatalf("genesis summary ok=%v err=%v", ok, err)
	}
	a := &app{chain: svc}

	get := func(q string) map[string]any {
		t.Helper()
		rr := httptest.NewRecorder()
		a.handleReportsBlocks(rr, httptest.NewRequest(http.MethodGet, "/api/reports/blocks?q="+url.QueryEscape(q), nil))
		if rr.Code != http.StatusOK {
			t.Fatalf("q=%q status %d body %s", q, rr.Code, rr.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	hit := get(genesis.Hash[:12])
	if hit["lookup"] != true || hit["found"] != true {
		t.Fatalf("prefix lookup: %v", hit)
	}
	rows, _ := hit["blocks"].([]any)
	if len(rows) != 1 {
		t.Fatalf("want 1 row, got %v", hit["blocks"])
	}
	if row, _ := rows[0].(map[string]any); row["hash"] != genesis.Hash {
		t.Fatalf("wrong block %v", row)
	}

	miss := get("task-poh-ffffffffffffffff")
	if miss["lookup"] != true || miss["found"] != false {
		t.Fatalf("miss lookup: %v", miss)
	}
	if rows, _ := miss["blocks"].([]any); len(rows) != 0 {
		t.Fatalf("miss must return empty blocks, got %v", miss["blocks"])
	}
}

func TestReportsBlocksQueryFallsBackToCanonicalTask(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "canon-q.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	svc := chain.New(db)
	if _, _, err := svc.InitGenesis(ctx, "HMC-1111111111111111"); err != nil {
		t.Fatal(err)
	}

	const taskID = "task-poh-1f67035d5a4bbf9a"
	canon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/reports/blocks" || r.URL.Query().Get("q") != taskID {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"lookup": true,
			"found":  true,
			"blocks": []chain.BlockSummary{{
				Index:         671069,
				TimestampUnix: 1798391172,
				TaskKind:      "poh_wasm_v1",
				TaskID:        taskID,
				Hash:          "697bf946f4b378a7b606f5b7cb7ec6d237da7551c536c995d2e5db65a3d5ae49",
				HashPrefix:    "697bf946f4b378a7…",
				MinerAddress:  "HMC-91fe007e4036c602",
			}},
			"blocks_source": "local_ledger",
		})
	}))
	defer canon.Close()

	t.Setenv("HACKME_CANONICAL_CHAIN_URL", canon.URL)
	t.Setenv("HACKME_DESKTOP_MODE", "1")
	t.Setenv("HACKME_PUBLIC_AUTHORITY_BASE", "")

	a := &app{chain: svc}
	rr := httptest.NewRecorder()
	a.handleReportsBlocks(rr, httptest.NewRequest(http.MethodGet, "/api/reports/blocks?q="+url.QueryEscape(taskID), nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rr.Code, rr.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["lookup"] != true || out["found"] != true || out["blocks_source"] != "canonical_peer" {
		t.Fatalf("canonical fallback: %v", out)
	}
	rows, _ := out["blocks"].([]any)
	if len(rows) != 1 {
		t.Fatalf("want 1 canonical row, got %v", out["blocks"])
	}
	row, _ := rows[0].(map[string]any)
	if row["task_id"] != taskID || row["index"] != float64(671069) {
		t.Fatalf("wrong canonical row %v", row)
	}
}

package workersettle

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/netutil"
)

// RunSUP settles coordinator SUP accrual by SUP transfer from the settlement wallet
// (Economics v2: blocks mint SUP to that wallet; admin mint is retired). It runs only once the
// chain reports admin_mint_retired — before v2, settle_worker_sup.sh mints as before.
//
// Same safety contract as the HMC Run: durable intent before the send, tx_hash stamped before
// apply, the watermark moves only after the chain shows the tx included, and an advanced nonce
// without a verifiable tx keeps the intent (never re-send, never double-pay). It shares the HMC
// settler flock so the two never interleave on the same ledger.
func RunSUP(ctx context.Context, cfg Config) (Result, error) {
	cfg.ResolveStateDB()
	lg := cfg.logger()
	var out Result
	if err := cfg.checkHostname(); err != nil {
		return out, err
	}
	if err := cfg.loadTokensFromSecrets(); err != nil {
		return out, err
	}
	if strings.TrimSpace(cfg.AdminToken) == "" || strings.TrimSpace(cfg.CoordAdminToken) == "" {
		return out, fmt.Errorf("ADMIN_TOKEN and COORD_ADMIN_TOKEN are required")
	}
	if err := cfg.checkLedgerPath(); err != nil {
		return out, err
	}
	minUnits := HMCToUnits(envFloat("MIN_SETTLE_SUP", 0.01))
	reserveUnits := HMCToUnits(envFloat("SUP_TREASURY_RESERVE", 0.001))
	if reserveUnits < chain.DefaultSUPTransferMinFee {
		reserveUnits = chain.DefaultSUPTransferMinFee // the payer also pays the SUP fee
	}
	maxChunk := HMCToUnits(envFloat("SUP_SETTLE_MAX_CHUNK", 5))

	if err := os.MkdirAll(filepath.Dir(cfg.StateJSON), 0o700); err != nil && filepath.Dir(cfg.StateJSON) != "." {
		return out, err
	}
	unlock, held, err := tryFlock(cfg.StateJSON + ".flock")
	if err != nil {
		return out, err
	}
	if !held {
		lg.Printf("sup: skip, another settler holds %s.flock", cfg.StateJSON)
		out.SkippedLock = true
		return out, nil
	}
	defer unlock()

	client := netutil.HTTPClientNoRedirect(time.Duration(settleHTTPTimeoutSec(cfg)) * time.Second)
	if client == nil {
		// Parity with HMC Run: never follow redirects (Admin-Token on settle POSTs).
		client = &http.Client{Timeout: time.Duration(cfg.HTTPTimeoutSec) * time.Second, CheckRedirect: netutil.DenyAdminTokenRedirect}
	}
	retired, err := fetchSUPMintRetired(ctx, client, cfg.ChainBase)
	if err != nil {
		return out, fmt.Errorf("sup economics: %w", err)
	}
	if !retired {
		lg.Printf("sup: admin mint not retired (pre Economics v2) — settle_worker_sup.sh mints; nothing to do")
		return out, nil
	}

	store, err := Open(cfg.StateDB)
	if err != nil {
		return out, err
	}
	defer store.Close()

	// Same first-migration guard as RunHMC. RunSUP used to advance settled_sup
	// while migrated_from_json was still 0, so a later HMC migrate could write a
	// stale JSON watermark over the live SUP total and the next pass paid again.
	if _, err := store.MigrateFromJSON(ctx, cfg.StateJSON); err != nil {
		if !os.IsNotExist(err) && !strings.Contains(err.Error(), "migrate json missing") {
			return out, fmt.Errorf("migrate: %w", err)
		}
		if _, stErr := os.Stat(cfg.StateJSON); os.IsNotExist(stErr) {
			_ = os.WriteFile(cfg.StateJSON, []byte(`{"workers":{},"meta":{"last_force_unix":0}}`), 0o600)
			if _, err2 := store.MigrateFromJSON(ctx, cfg.StateJSON); err2 != nil {
				return out, fmt.Errorf("migrate: %w", err2)
			}
		} else {
			return out, fmt.Errorf("migrate: %w", err)
		}
	}

	stats, err := fetchWorkStats(ctx, client, cfg.CoordURL, cfg.CoordAdminToken)
	if err != nil {
		return out, fmt.Errorf("coord stats: %w", err)
	}
	payer, err := fetchWalletAddress(ctx, client, cfg.ChainBase, cfg.AdminToken)
	if err != nil || payer == "" {
		return out, fmt.Errorf("resolve payer wallet: %w", err)
	}
	unlockPayer, heldPayer, err := lockPayer(ctx, cfg, payer, "sup")
	if err != nil {
		return out, err
	}
	if !heldPayer {
		lg.Printf("sup: skip, another settler is sending from payer %s", payer)
		out.SkippedLock = true
		return out, nil
	}
	defer unlockPayer()
	raw, _ := stats["workers"].(map[string]any)
	sent := 0
	for wid, v := range raw {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		if len(cfg.Allowlist) > 0 {
			if _, ok := cfg.Allowlist[wid]; !ok {
				continue
			}
		}
		if anyBool(m["address_conflict"]) {
			lg.Printf("sup: skip %s: address_conflict", wid)
			continue
		}
		toAddr := firstNonEmpty(cfg.WorkerPayoutMap[wid], mapString(m, "payout_address"))
		if toAddr == "" || toAddr == payer {
			continue
		}
		accrued := HMCToUnits(anyFloat(m["payout_sup"]))
		row, err := store.GetWorker(ctx, wid)
		if err != nil {
			lg.Printf("sup: skip %s: %v", wid, err)
			continue
		}
		d := ComputeAccrualDelta(accrued, row.SettledSUPUnits, row.SessionAnchorSUPU)
		if d.NeedAnchor {
			if err := store.SetSessionAnchorSUP(ctx, wid, UnitsToHMC(d.NewAnchorUnits), false); err != nil {
				lg.Printf("sup: anchor %s: %v", wid, err)
				continue
			}
		} else if d.ClearAnchor {
			_ = store.SetSessionAnchorSUP(ctx, wid, 0, true)
		}

		// Crash recovery / ambiguity: an intent exists — confirm it, never re-send blindly.
		if pendRaw := strings.TrimSpace(row.PendingSUPJSON); pendRaw != "" {
			var pend struct {
				TxHash     string `json:"tx_hash"`
				DeltaUnits uint64 `json:"delta_units"`
				Payout     string `json:"payout_address"`
				Nonce      uint64 `json:"nonce"`
			}
			_ = json.Unmarshal([]byte(pendRaw), &pend)
			if pend.TxHash == "" {
				// Mirror HMC stranded resolver: never settle on nonce movement alone
				// (unrelated SUP pay or shared payout would false-settle / double-credit).
				payTo := firstNonEmpty(pend.Payout, toAddr)
				supPend := pendingSettle{DeltaUnits: pend.DeltaUnits, PayoutAddress: payTo, Nonce: int64(pend.Nonce)}
				switch res := resolveStrandedSUPPending(ctx, client, cfg.ChainBase, payer, payTo, supPend); res.Outcome {
				case strandedPaid:
					if used, uerr := store.SUPTxHashKnown(ctx, res.TxHash); uerr != nil || used {
						lg.Printf("sup: stranded %s kept: candidate tx=%s already recorded (err=%v)", wid, res.TxHash, uerr)
						continue
					}
					if err := store.AttachSUPTxHash(ctx, wid, res.TxHash); err != nil {
						lg.Printf("sup: resolve %s: attach tx=%s: %v", wid, res.TxHash, err)
						continue
					}
					_ = store.AppendLedger(ctx, "sup_stranded_resolved_paid", wid, pend.DeltaUnits, 0, 0, 0, 0, 0,
						fmt.Sprintf("tx=%s nonce=%d", res.TxHash, res.Nonce))
					lg.Printf("sup: resolved stranded %s: paid on chain tx=%s nonce=%d (applied by recovery next cycle)", wid, res.TxHash, res.Nonce)
					continue
				case strandedUnsent:
					if err := store.ClearPendingSUP(ctx, wid); err != nil {
						lg.Printf("sup: resolve %s: clear: %v", wid, err)
						continue
					}
					_ = store.AppendLedger(ctx, "sup_stranded_resolved_unsent", wid, pend.DeltaUnits, 0, 0, 0, 0, 0,
						fmt.Sprintf("intent nonce %d: every slot taken by another included SUP transfer", pend.Nonce))
					lg.Printf("sup: resolved stranded %s: never sent (nonce %d) — cleared, re-paid next cycle", wid, pend.Nonce)
					continue
				default:
					lg.Printf("sup: stranded %s kept: %s", wid, res.Reason)
					if cfg.ClearPendingForce {
						if err := store.ClearPendingSUP(ctx, wid); err != nil {
							lg.Printf("sup: CLEAR_PENDING_HMC_FORCE %s: clear: %v", wid, err)
							continue
						}
						_ = store.AppendLedger(ctx, "sup_clear_pending_force", wid, pend.DeltaUnits, 0, 0, 0, 0, 0, res.Reason)
						lg.Printf("sup: CLEAR_PENDING_HMC_FORCE cleared stranded %s (%s) — operator escape hatch", wid, res.Reason)
						continue
					}
					if envBool("CLEAR_PENDING_SUP") {
						lg.Printf("sup: CLEAR_PENDING_SUP refused for %s: stranded kept (%s); set CLEAR_PENDING_HMC_FORCE=1 to force", wid, res.Reason)
					}
					continue
				}
			}
			if pend.TxHash != "" {
				okIncl, rejected, _ := verifySUPTxIncluded(ctx, client, cfg.ChainBase, pend.TxHash, cfg.TxWaitSec)
				if rejected {
					// The chain refused this exact tx: it can never apply, so the intent is safe to drop.
					_ = store.ClearPendingSUP(ctx, wid)
					_ = store.AppendLedger(ctx, "sup_pending_rejected", wid, pend.DeltaUnits, 0, 0, 0, 0, 0, pend.TxHash)
					lg.Printf("sup: %s tx=%s rejected by chain — intent cleared, retried next run", wid, pend.TxHash)
					continue
				}
				if okIncl {
					anchor := d.BaselineUnits + pend.DeltaUnits
					if err := store.ApplySettleSUPUnits(ctx, wid, firstNonEmpty(pend.Payout, toAddr), pend.TxHash,
						row.SettledSUPUnits+pend.DeltaUnits, anchor, !d.Rebase); err != nil {
						lg.Printf("sup: recover apply %s: %v", wid, err)
						continue
					}
					lg.Printf("sup: recovered %s tx=%s +%d units", wid, pend.TxHash, pend.DeltaUnits)
					out.SettledAny = true
					continue
				}
			}
			lg.Printf("sup: skip %s: pending SUP intent not confirmed (tx=%q) — not re-sending", wid, pend.TxHash)
			continue
		}
		if !ShouldSettle(d.DeltaUnits, minUnits, false, 0) || d.DeltaUnits == 0 {
			continue
		}
		// Sequential sends share one payer nonce. Read balance and nonce only after
		// the previous transfer has left the pool, then the next worker cannot reuse
		// a nonce that the in-flight send already consumed.
		if sent > 0 && cfg.Sequential {
			_ = waitSUPPoolClear(ctx, client, cfg.ChainBase, cfg.TxWaitSec)
		}
		bal, nonce, err := fetchSUPState(ctx, client, cfg.ChainBase, payer)
		if err != nil {
			lg.Printf("sup: ERROR %s: payer state: %v", wid, err)
			continue
		}
		pay := CapChunk(d.DeltaUnits, bal, reserveUnits+chain.DefaultSUPTransferMinFee, maxChunk)
		if pay == 0 {
			lg.Printf("sup: ERROR %s: settlement wallet SUP %s too low", wid, fmtUnits(bal))
			continue
		}
		if err := store.SetPendingSUPUnits(ctx, wid, toAddr, pay, int64(nonce)); err != nil {
			lg.Printf("sup: ERROR intent %s: %v", wid, err)
			continue
		}
		resp, code, sendErr := sendSUPTransfer(ctx, client, cfg, payer, toAddr, pay, nonce)
		if !txResponseOK(resp) {
			_, nonceAfter, _ := fetchSUPState(ctx, client, cfg.ChainBase, payer)
			if nonceAfter > nonce {
				lg.Printf("sup: ALERT ambiguous %s: nonce %d->%d without tx_hash — intent kept", wid, nonce, nonceAfter)
				_ = store.AppendLedger(ctx, "sup_ambiguous_pending", wid, pay, 0, 0, 0, 0, 0, fmt.Sprintf("nonce %d->%d code=%s", nonce, nonceAfter, code))
			} else if inflight, ierr := findSUPInflight(ctx, client, cfg.ChainBase, payer, toAddr, pay); ierr != nil || inflight != "" {
				// Confirmed nonce does not see a tx still in the mempool: a lost response must
				// not clear the intent (the next run re-sent at the new nonce — double pay).
				if inflight != "" {
					// AZ #3: never attribute one pool transfer to two workers sharing payout+amount.
					if used, uerr := store.SUPTxHashKnown(ctx, inflight); uerr != nil || used {
						lg.Printf("sup: %s mempool tx=%s already recorded — intent kept (err=%v)", wid, inflight, uerr)
					} else if aerr := store.AttachSUPTxHash(ctx, wid, inflight); aerr == nil {
						lg.Printf("sup: %s response lost but tx %s is in the mempool — attached", wid, inflight)
					}
				} else {
					lg.Printf("sup: ALERT %s: send failed and mempool lookup failed (%v) — intent kept", wid, ierr)
				}
			} else {
				// Empty body + unchanged nonce + empty mempool is not proof the transfer never
				// happened (lost HTTP response race). Match HMC: keep intent; only an explicit
				// chain reject clears. Clearing here double-pays on the next tick.
				lg.Printf("sup: ERROR %s -> %s: %v %s — pending retained (no definitive reject)", wid, toAddr, sendErr, code)
				_ = store.AppendLedger(ctx, "sup_send_failed_keep_pending", wid, pay, 0, 0, 0, 0, 0, code)
			}
			continue
		}
		txHash := strings.TrimSpace(asString(resp["tx_hash"]))
		if txHash == "" {
			lg.Printf("sup: ALERT %s: OK without tx_hash — intent kept", wid)
			continue
		}
		if err := store.AttachSUPTxHash(ctx, wid, txHash); err != nil {
			lg.Printf("sup: ALERT %s: cannot stamp tx_hash=%s (%v) — intent kept", wid, txHash, err)
			continue
		}
		if okIncl, _, _ := verifySUPTxIncluded(ctx, client, cfg.ChainBase, txHash, cfg.TxWaitSec); !okIncl {
			lg.Printf("sup: %s tx=%s not confirmed yet — next run recovers it", wid, txHash)
			continue
		}
		anchor := d.BaselineUnits + pay
		if err := store.ApplySettleSUPUnits(ctx, wid, toAddr, txHash, row.SettledSUPUnits+pay, anchor, !d.Rebase); err != nil {
			lg.Printf("sup: ERROR apply %s: %v", wid, err)
			continue
		}
		lg.Printf("sup: settled %s -> %s %s SUP tx=%s", wid, toAddr, fmtUnits(pay), txHash)
		out.SettledAny = true
		sent++
	}
	out.PayoutsSent = sent
	_ = store.ExportJSONToFile(ctx, cfg.StateJSON)
	return out, nil
}

func fetchSUPMintRetired(ctx context.Context, client *http.Client, base string) (bool, error) {
	m, err := getJSON(ctx, client, strings.TrimRight(base, "/")+"/api/sup/economics")
	if err != nil {
		return false, err
	}
	ec, _ := m["economics"].(map[string]any)
	return anyBool(ec["admin_mint_retired"]), nil
}

// fetchSUPState returns the payer's SUP balance and next SUP nonce (absent ⇒ 0).
func fetchSUPState(ctx context.Context, client *http.Client, base, addr string) (uint64, uint64, error) {
	m, err := getJSON(ctx, client, strings.TrimRight(base, "/")+"/api/address/"+addr)
	if err != nil {
		return 0, 0, err
	}
	return anyUint64(m["balance_sup_units"]), anyUint64(m["sup_next_nonce"]), nil
}

func sendSUPTransfer(ctx context.Context, client *http.Client, cfg Config, from, to string, amount, nonce uint64) (map[string]any, string, error) {
	body, _ := json.Marshal(map[string]any{
		"tx_type": "transfer_sup_v1", "from": from, "to": to, "amount_units": amount,
		"fee_units": chain.DefaultSUPTransferMinFee, "nonce": nonce,
		"timestamp_unix": time.Now().Unix(), "memo": "worker_sup_settlement",
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.ChainBase, "/")+"/api/sup/tx/send", bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", cfg.AdminToken)
	resp, err := client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m == nil {
		return nil, "", fmt.Errorf("http %d: %s", resp.StatusCode, truncate(string(raw), 200))
	}
	return m, asString(m["code"]), nil
}

// verifySUPTxIncluded waits for a definitive status: included, or rejected (never applies).
func verifySUPTxIncluded(ctx context.Context, client *http.Client, base, txHash string, waitSec int) (included, rejected bool, err error) {
	if waitSec <= 0 {
		waitSec = 90
	}
	deadline := time.Now().Add(time.Duration(waitSec) * time.Second)
	for time.Now().Before(deadline) {
		m, gerr := getJSON(ctx, client, strings.TrimRight(base, "/")+"/api/sup/tx/"+strings.TrimSpace(txHash))
		if gerr == nil {
			switch strings.TrimSpace(asString(m["status"])) {
			case "included":
				return true, false, nil
			case "rejected":
				return false, true, nil
			}
		}
		select {
		case <-ctx.Done():
			return false, false, ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return false, false, nil
}

func waitSUPPoolClear(ctx context.Context, client *http.Client, base string, waitSec int) error {
	deadline := time.Now().Add(time.Duration(waitSec) * time.Second)
	for time.Now().Before(deadline) {
		if m, err := getJSON(ctx, client, strings.TrimRight(base, "/")+"/api/sup/tx/pool"); err == nil {
			if txs, _ := m["txs"].([]any); len(txs) == 0 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
	return fmt.Errorf("sup tx pool still pending after %ds", waitSec)
}

func getJSON(ctx context.Context, client *http.Client, url string) (map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("http %d", resp.StatusCode)
	}
	var m map[string]any
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

// findSUPInflight returns the hash of a pending SUP transfer payer→to of amount in the node's
// mempool ("" when none; err when the lookup failed).
func findSUPInflight(ctx context.Context, client *http.Client, base, payer, to string, amount uint64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/api/sup/tx/pool", nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("sup pool: http %d", resp.StatusCode)
	}
	var m struct {
		Txs []struct {
			TxHash      string `json:"tx_hash"`
			From        string `json:"from"`
			To          string `json:"to"`
			AmountUnits uint64 `json:"amount_units"`
		} `json:"txs"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&m); err != nil {
		return "", err
	}
	for _, t := range m.Txs {
		if t.From == payer && t.To == to && t.AmountUnits == amount && strings.TrimSpace(t.TxHash) != "" {
			return t.TxHash, nil
		}
	}
	return "", nil
}

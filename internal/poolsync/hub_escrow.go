package poolsync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/netutil"
)

// PrepaidAlgebraicMintAllowed is the documented break-glass for minting/accepting
// hubv1 tickets without a live GetFuzzEscrow row on the linked hub node.
// Production D1 should leave this unset and open escrow on the command-node ledger.
func PrepaidAlgebraicMintAllowed() bool {
	return envTruthy("HACKME_ORDERS_PREPAID_ALLOW_ALGEBRAIC_MINT")
}

// HubEscrowProbeURL returns the command-node / Orders base used for escrow RPC.
func HubEscrowProbeURL(fallback string) string {
	fallback = strings.TrimRight(strings.TrimSpace(fallback), "/")
	if fallback != "" {
		return fallback
	}
	for _, k := range []string{
		"HACKME_COORDINATOR_ORDERS_URL",
		"HACKME_CANONICAL_CHAIN_URL",
		"HACKME_PUBLIC_AUTHORITY_BASE",
	} {
		if v := strings.TrimRight(strings.TrimSpace(os.Getenv(k)), "/"); v != "" {
			return v
		}
	}
	return ""
}

// FetchHubFuzzEscrow loads GET /api/fuzz/campaigns/{id}/escrow from the hub node.
func FetchHubFuzzEscrow(ctx context.Context, baseURL, adminToken, campaignID string) (*chain.FuzzEscrowRow, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	campaignID = strings.TrimSpace(campaignID)
	if baseURL == "" {
		return nil, fmt.Errorf("hub escrow: orders/hub URL not configured")
	}
	if campaignID == "" {
		return nil, fmt.Errorf("hub escrow: campaign_id required")
	}
	u, err := url.Parse(baseURL + "/api/fuzz/campaigns/" + url.PathEscape(campaignID) + "/escrow")
	if err != nil {
		return nil, fmt.Errorf("hub escrow: bad url: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if tok := strings.TrimSpace(adminToken); tok != "" {
		req.Header.Set("X-Hackme-Admin-Token", tok)
	}
	cl := netutil.HTTPClientNoRedirect(4 * time.Second)
	res, err := cl.Do(req)
	if err != nil {
		return nil, fmt.Errorf("hub escrow: %w", err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == http.StatusNotFound {
		return nil, chain.ErrFuzzEscrowNotFound
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("hub escrow: HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body)))
	}
	var wrap struct {
		OK     bool                 `json:"ok"`
		Escrow *chain.FuzzEscrowRow `json:"escrow"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil {
		return nil, fmt.Errorf("hub escrow: decode: %w", err)
	}
	if wrap.Escrow == nil {
		return nil, chain.ErrFuzzEscrowNotFound
	}
	return wrap.Escrow, nil
}

// FetchHubSettleApplied asks the hub whether event_id is already on the ledger.
func FetchHubSettleApplied(ctx context.Context, baseURL, adminToken, eventID string) (bool, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	eventID = strings.TrimSpace(eventID)
	if baseURL == "" {
		return false, fmt.Errorf("hub settle: orders/hub URL not configured")
	}
	if eventID == "" {
		return false, fmt.Errorf("hub settle: event_id required")
	}
	u, err := url.Parse(baseURL + "/api/fuzz/settle/applied")
	if err != nil {
		return false, err
	}
	q := u.Query()
	q.Set("event_id", eventID)
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return false, err
	}
	if tok := strings.TrimSpace(adminToken); tok != "" {
		req.Header.Set("X-Hackme-Admin-Token", tok)
	}
	cl := netutil.HTTPClientNoRedirect(4 * time.Second)
	res, err := cl.Do(req)
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 1<<16))
	if res.StatusCode != http.StatusOK {
		return false, fmt.Errorf("hub settle: HTTP %d", res.StatusCode)
	}
	var wrap struct {
		Applied bool `json:"applied"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil {
		return false, err
	}
	return wrap.Applied, nil
}

// EscrowBudgetCoveringClaim is the minimum open-escrow BudgetHMC that backs a prepaid
// claim. Under Economics v2 the escrow row holds the post-fee lock while clients often
// claim the customer price; comparing row < price always rejects legitimate v2 escrows.
// tipHeight is the hub tip used for fee eras. tipHeight==0 means tip unknown: require the
// full claim (pre-v2 / conservative). Callers with a live tip must pass it so post-fork
// price claims match the post-fee row (do not invent activation height — that under-covered
// campaigns for ~10% before block 550000).
func EscrowBudgetCoveringClaim(claimHMC float64, tipHeight uint64) float64 {
	if claimHMC <= 0 {
		return 0
	}
	if tipHeight == 0 || !chain.EconomicsV2ActiveForIndex(tipHeight+1) {
		return claimHMC
	}
	priceUnits := chain.HMCToUnits(claimHMC)
	if priceUnits == 0 {
		return claimHMC
	}
	_, rem := chain.OrderFeeV2FromPrice(tipHeight, priceUnits, chain.FeeAssetHMC)
	return chain.UnitsToHMC(rem)
}

// escrowNeedForOpenRow is the lock a specific open row must hold for claimHMC.
// A v1 row (empty fee_asset) locked 100% of the customer price. The tip's fee
// era does not shrink that requirement: after the fork a 100 HMC v1 lock must
// not cover a ~111 HMC price. A v2 row already stores the post-fee budget, so
// the tip-era remainder is the right floor.
func escrowNeedForOpenRow(row *chain.FuzzEscrowRow, claimHMC float64, tipHeight uint64) float64 {
	if row == nil || strings.TrimSpace(row.FeeAsset) == "" {
		return claimHMC
	}
	return EscrowBudgetCoveringClaim(claimHMC, tipHeight)
}

// MatchOpenHubEscrowForPrepaid checks an open hub escrow covers the claimed prepaid budget.
// Prefer MatchOpenHubEscrowForPrepaidAt with a live tip after Economics v2.
func MatchOpenHubEscrowForPrepaid(row *chain.FuzzEscrowRow, campaignID string, budgetHMC float64, budgetRuns int, wantFP string) error {
	return MatchOpenHubEscrowForPrepaidAt(row, campaignID, budgetHMC, budgetRuns, wantFP, 0)
}

// MatchOpenHubEscrowForPrepaidAt is MatchOpenHubEscrowForPrepaid with an explicit hub tip
// for Economics v2 fee math.
func MatchOpenHubEscrowForPrepaidAt(row *chain.FuzzEscrowRow, campaignID string, budgetHMC float64, budgetRuns int, wantFP string, tipHeight uint64) error {
	if row == nil {
		return chain.ErrFuzzEscrowNotFound
	}
	campaignID = strings.TrimSpace(campaignID)
	if campaignID == "" {
		return fmt.Errorf("hub escrow: campaign_id required")
	}
	if id := strings.TrimSpace(row.CampaignID); id != "" && !strings.EqualFold(id, campaignID) {
		return fmt.Errorf("hub escrow: campaign_id mismatch")
	}
	st := strings.ToLower(strings.TrimSpace(row.Status))
	if st != "open" {
		return fmt.Errorf("hub escrow: status %q not open", row.Status)
	}
	if budgetHMC <= 0 {
		return fmt.Errorf("hub escrow: budget_hmc required")
	}
	need := escrowNeedForOpenRow(row, budgetHMC, tipHeight)
	if row.BudgetHMC+1e-9 < need {
		return fmt.Errorf("hub escrow: budget_hmc %.4f below claim %.4f (need >= %.4f after order fee)", row.BudgetHMC, budgetHMC, need)
	}
	if budgetRuns > 0 && row.BudgetRuns < budgetRuns {
		return fmt.Errorf("hub escrow: budget_runs %d below claim %d", row.BudgetRuns, budgetRuns)
	}
	// Fingerprint may bind the customer price (ticket mint) or the post-fee row
	// (stampEscrowBudgetClaim / publish). Accept either once coverage passed.
	fpClaim := EscrowPrepaidFingerprintParts(campaignID, budgetHMC, budgetRuns, "open")
	fpRow := EscrowPrepaidFingerprintParts(campaignID, row.BudgetHMC, budgetRuns, "open")
	wantFP = strings.ToLower(strings.TrimSpace(wantFP))
	if wantFP == "" || (!strings.EqualFold(fpClaim, wantFP) && !strings.EqualFold(fpRow, wantFP)) {
		return fmt.Errorf("hub escrow: escrow_fingerprint mismatch for open claim")
	}
	return nil
}

// VerifyHubPrepaidEscrowLive fetches hub escrow and matches the prepaid claim.
// When algebraic break-glass is on, skips the RPC (returns nil).
func VerifyHubPrepaidEscrowLive(ctx context.Context, baseURL, adminToken, campaignID string, budgetHMC float64, budgetRuns int, wantFP string) error {
	return VerifyHubPrepaidEscrowLiveAt(ctx, baseURL, adminToken, campaignID, budgetHMC, budgetRuns, wantFP, 0)
}

// VerifyHubPrepaidEscrowLiveAt is VerifyHubPrepaidEscrowLive with an explicit hub tip for
// Economics v2 fee math (pass workManager tip; 0 = conservative full-claim coverage).
func VerifyHubPrepaidEscrowLiveAt(ctx context.Context, baseURL, adminToken, campaignID string, budgetHMC float64, budgetRuns int, wantFP string, tipHeight uint64) error {
	if PrepaidAlgebraicMintAllowed() {
		return nil
	}
	row, err := FetchHubFuzzEscrow(ctx, baseURL, adminToken, campaignID)
	if err != nil {
		return err
	}
	return MatchOpenHubEscrowForPrepaidAt(row, campaignID, budgetHMC, budgetRuns, wantFP, tipHeight)
}

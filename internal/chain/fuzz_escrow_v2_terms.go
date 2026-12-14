package chain

// Private prototype terms, not a published wire decoder. Binding to the public
// contract and strict raw-envelope decoding are separate reviewed increments.
import (
	"math"
	"strings"
	"unicode/utf8"
)

type escrowV2Open struct {
	CampaignID       string `json:"campaign_id"`
	PayerAddress     string `json:"payer_address"`
	DebitAddress     string `json:"debit_address"`
	DebitUnits       uint64 `json:"debit_units"`
	BudgetUnits      uint64 `json:"budget_units"`
	RunsPoolUnits    uint64 `json:"runs_pool_units"`
	BountyPoolUnits  uint64 `json:"bounty_pool_units"`
	BudgetRuns       uint64 `json:"budget_runs"`
	PerRunUnits      uint64 `json:"per_run_units"`
	EscrowSplit      string `json:"escrow_split"`
	FeeAsset         string `json:"fee_asset"`
	FeeBurnUnits     uint64 `json:"fee_burn_units"`
	FeePlatformUnits uint64 `json:"fee_platform_units"`
	FeeSUPUnits      uint64 `json:"fee_sup_units"`
}

// Local legacy-shaped admission adapter only. Never use it for v1 replay.
// Negative legacy counts convert out of the supported signed database range.
func escrowV2TermsFromLegacy(o FuzzEscrowOpenBody) escrowV2Open {
	return escrowV2Open{
		CampaignID: o.CampaignID, PayerAddress: o.PayerAddress, DebitAddress: o.DebitAddress,
		DebitUnits: o.DebitUnits, BudgetUnits: o.BudgetUnits, RunsPoolUnits: o.RunsPoolUnits,
		BountyPoolUnits: o.BountyPoolUnits, BudgetRuns: uint64(o.BudgetRuns), PerRunUnits: o.PerRunUnits,
		EscrowSplit: o.EscrowSplit, FeeAsset: o.FeeAsset, FeeBurnUnits: o.FeeBurnUnits,
		FeePlatformUnits: o.FeePlatformUnits, FeeSUPUnits: o.FeeSUPUnits,
	}
}

func escrowV2TermsUTF8(o escrowV2Open) bool {
	for _, s := range []string{o.CampaignID, o.PayerAddress, o.DebitAddress, o.EscrowSplit, o.FeeAsset} {
		if !utf8.ValidString(s) {
			return false
		}
	}
	return true
}

// One deterministic terms gate for local reservation and canonical booking.
// Availability, authorization and public protocol binding are separate concerns.
func escrowV2TermsCode(o escrowV2Open) string {
	if !escrowV2TermsUTF8(o) || o.CampaignID == "" || len(o.CampaignID) > 256 || strings.TrimSpace(o.CampaignID) != o.CampaignID || o.DebitAddress == "" || len(o.DebitAddress) > 128 || strings.TrimSpace(o.DebitAddress) != o.DebitAddress || o.DebitUnits == 0 || o.BudgetUnits == 0 || o.BudgetRuns == 0 || len(o.PayerAddress) > 128 || (o.PayerAddress != "" && o.PayerAddress != OrdersPrepaidNormalizeAddr(o.PayerAddress)) {
		return "malformed_body"
	}
	if o.FeeAsset != "" && o.FeeAsset != FeeAssetHMC && o.FeeAsset != FeeAssetSUP {
		return "invalid_fee_asset"
	}
	if o.EscrowSplit != "20_80" && o.EscrowSplit != "40_60" && o.EscrowSplit != "50_50" {
		return "invalid_split"
	}
	for _, n := range []uint64{o.DebitUnits, o.BudgetUnits, o.RunsPoolUnits, o.BountyPoolUnits, o.BudgetRuns, o.PerRunUnits, o.FeeBurnUnits, o.FeePlatformUnits, o.FeeSUPUnits} {
		if n > math.MaxInt64 {
			return "amount_out_of_range"
		}
	}
	if o.RunsPoolUnits == 0 || o.PerRunUnits == 0 || o.RunsPoolUnits > math.MaxUint64-o.BountyPoolUnits || o.RunsPoolUnits+o.BountyPoolUnits != o.BudgetUnits || o.BudgetRuns > math.MaxUint64/o.PerRunUnits || o.PerRunUnits*o.BudgetRuns != o.RunsPoolUnits || (o.PayerAddress != "" && o.DebitAddress != DevFeeAddress) {
		return "amount_mismatch"
	}
	var hmcFee uint64
	if o.FeeBurnUnits > math.MaxUint64-o.FeePlatformUnits {
		return "amount_mismatch"
	}
	legs := o.FeeBurnUnits + o.FeePlatformUnits
	switch o.FeeAsset {
	case "":
		if legs != 0 || o.FeeSUPUnits != 0 {
			return "amount_mismatch"
		}
	case FeeAssetHMC:
		if o.FeeSUPUnits != 0 {
			return "amount_mismatch"
		}
		hmcFee = legs
	case FeeAssetSUP:
		if SUPFeeRateToHMCFee == 0 || legs > math.MaxUint64/SUPFeeRateToHMCFee || legs*SUPFeeRateToHMCFee != o.FeeSUPUnits {
			return "amount_mismatch"
		}
	}
	if hmcFee > math.MaxUint64-o.BudgetUnits || o.BudgetUnits+hmcFee != o.DebitUnits {
		return "amount_mismatch"
	}
	return ""
}

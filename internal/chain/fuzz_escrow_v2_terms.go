package chain

// Shared public terms for the inert reservation/kernel components.
// No raw-envelope entry point or production dispatcher is registered.
import "hackme/api/escrowv2"

type escrowV2Open = escrowv2.Open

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

// One deterministic terms gate for local reservation and canonical booking.
// Availability, authorization and endpoint wiring remain separate concerns.
func escrowV2TermsCode(o escrowV2Open) string {
	// The placeholder is used only for operation-independent terms validation.
	// The canonical kernel also validates the actual operation ID.
	if (escrowv2.Body{OperationID: "terms", Open: o}).ValidateTerms() != nil {
		return "invalid_terms"
	}
	if o.PayerAddress != "" && o.DebitAddress != DevFeeAddress {
		return "invalid_custody"
	}
	return ""
}

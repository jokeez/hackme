// Package escrowv2 defines a proposed forward escrow body. It does not submit,
// authorize, include or dispatch operations. No live endpoint accepts this body.
package escrowv2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
)

const Kind = "fuzz_escrow_open_v2"
const MaxBodyBytes = 4096

// Body's declaration order and tags define the canonical JSON field order.
// The kind is the version; no redundant version member is permitted.
type Body struct {
	OperationID string `json:"operation_id"`
	Open        Open   `json:"open"`
}

// Open contains committed terms only. Time comes from the block, and wallet
// mirrors never authorize a canonical debit. Integers must not pass through a
// floating-point representation (JavaScript clients need lossless encoding).
type Open struct {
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

// CanonicalJSON returns the one wire encoding: UTF-8, no whitespace, all fields
// present in declaration order, no normalization or omitted zero/empty values.
// Validation is separate: malformed business terms can still have an identity.
func (b Body) CanonicalJSON() ([]byte, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	// Reject invalid UTF-8 and JSON string normalization, rather than assigning
	// one fingerprint to multiple distinct in-memory strings.
	var roundtrip Body
	if err := json.Unmarshal(raw, &roundtrip); err != nil {
		return nil, err
	}
	if roundtrip != b {
		return nil, errors.New("escrowv2: non-roundtrippable string")
	}
	if len(raw) > MaxBodyBytes {
		return nil, errors.New("escrowv2: body too large")
	}
	return raw, nil
}

// Fingerprint matches the typed BlockTx SHA-256 domain: kind + 0x1f + body.
// It is not a signature, authorization, receipt or proof of inclusion.
func (b Body) Fingerprint() (string, error) {
	raw, err := b.CanonicalJSON()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(Kind+"\x1f"), raw...))
	return hex.EncodeToString(sum[:]), nil
}

// DecodeCanonical accepts only the exact canonical encoding. Re-encoding and
// byte comparison reject duplicate/unknown/missing members, alternate case,
// null, trailing values, whitespace, reordered keys and alternate escapes.
// Structural decoding does not imply ValidateTerms or canonical funding.
func DecodeCanonical(raw []byte) (Body, error) {
	var b Body
	if len(raw) == 0 || len(raw) > MaxBodyBytes {
		return b, errors.New("escrowv2: body size")
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return Body{}, err
	}
	canonical, err := b.CanonicalJSON()
	if err != nil {
		return Body{}, err
	}
	if !bytes.Equal(raw, canonical) {
		return Body{}, errors.New("escrowv2: noncanonical body")
	}
	return b, nil
}

func identifier(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}
func address(s string, shortOnly bool) bool {
	if !strings.HasPrefix(s, "HMC-") {
		return false
	}
	tail := s[4:]
	if len(tail) != 16 && (shortOnly || len(tail) != 64) {
		return false
	}
	for _, c := range []byte(tail) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ValidateTerms checks the proposed state-independent admission contract. It
// does not check balances, signatures, tenant claims, fees/pricing policy or
// operation/campaign uniqueness. Those remain separate admission/apply gates.
// The inert chain kernel uses this schema; no live endpoint or dispatcher accepts it.
func (b Body) ValidateTerms() error {
	o := b.Open
	bad := func() error { return errors.New("escrowv2: invalid terms") }
	if !identifier(b.OperationID, 128) || !identifier(o.CampaignID, 256) || !address(o.DebitAddress, false) {
		return bad()
	}
	// Prepaid ledger keys use the normalized legacy form. The actual custody
	// address is a chain parameter and must be checked by admission/application.
	if o.PayerAddress != "" && !address(o.PayerAddress, true) {
		return bad()
	}
	if o.EscrowSplit != "20_80" && o.EscrowSplit != "40_60" && o.EscrowSplit != "50_50" {
		return bad()
	}
	for _, n := range []uint64{o.DebitUnits, o.BudgetUnits, o.RunsPoolUnits, o.BountyPoolUnits, o.BudgetRuns, o.PerRunUnits, o.FeeBurnUnits, o.FeePlatformUnits, o.FeeSUPUnits} {
		if n > math.MaxInt64 {
			return bad()
		}
	}
	if o.BudgetUnits == 0 || o.BudgetRuns == 0 || o.RunsPoolUnits == 0 || o.PerRunUnits == 0 || o.RunsPoolUnits > math.MaxInt64-o.BountyPoolUnits || o.RunsPoolUnits+o.BountyPoolUnits != o.BudgetUnits {
		return bad()
	}
	if o.PerRunUnits != 0 && o.BudgetRuns > math.MaxInt64/o.PerRunUnits {
		return bad()
	}
	if o.PerRunUnits*o.BudgetRuns != o.RunsPoolUnits || o.FeeBurnUnits > math.MaxInt64-o.FeePlatformUnits {
		return bad()
	}
	fee := o.FeeBurnUnits + o.FeePlatformUnits
	switch o.FeeAsset {
	case "HMC":
		if o.FeeSUPUnits != 0 || o.BudgetUnits > math.MaxInt64-fee || o.DebitUnits != o.BudgetUnits+fee {
			return bad()
		}
	case "SUP":
		// Proposed protocol fixes conversion at 1 SUP unit per HMC fee unit.
		if o.FeeSUPUnits != fee || o.DebitUnits != o.BudgetUnits {
			return bad()
		}
	default:
		return bad()
	}
	return nil
}

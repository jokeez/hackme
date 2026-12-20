// Package escrowclosev2 defines the canonical fuzz_escrow_close_v2 body.
// The kind stays unregistered until a future hub/witness activation height.
// Historical fuzz_escrow_close_v1 replay is a separate path.
package escrowclosev2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
)

const Kind = "fuzz_escrow_close_v2"
const MaxBodyBytes = 4096

// Body field order is the canonical JSON order. Zero refunds stay present.
type Body struct {
	OperationID       string `json:"operation_id"`
	CampaignID        string `json:"campaign_id"`
	RefundUnits       uint64 `json:"refund_units"`
	RunsRefundUnits   uint64 `json:"runs_refund_units"`
	BountyRefundUnits uint64 `json:"bounty_refund_units"`
	DebitAddress      string `json:"debit_address"`
	PayerAddress      string `json:"payer_address"`
}

func (b Body) CanonicalJSON() ([]byte, error) {
	raw, err := json.Marshal(b)
	if err != nil {
		return nil, err
	}
	var roundtrip Body
	if err := json.Unmarshal(raw, &roundtrip); err != nil {
		return nil, err
	}
	if roundtrip != b {
		return nil, errors.New("escrowclosev2: non-roundtrippable string")
	}
	if len(raw) > MaxBodyBytes {
		return nil, errors.New("escrowclosev2: body too large")
	}
	return raw, nil
}

func (b Body) Fingerprint() (string, error) {
	raw, err := b.CanonicalJSON()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(append([]byte(Kind+"\x1f"), raw...))
	return hex.EncodeToString(sum[:]), nil
}

func DecodeCanonical(raw []byte) (Body, error) {
	var b Body
	if len(raw) == 0 || len(raw) > MaxBodyBytes {
		return b, errors.New("escrowclosev2: body size")
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return Body{}, err
	}
	canonical, err := b.CanonicalJSON()
	if err != nil {
		return Body{}, err
	}
	if !bytes.Equal(raw, canonical) {
		return Body{}, errors.New("escrowclosev2: noncanonical body")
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

func address(s string) bool {
	if !strings.HasPrefix(s, "HMC-") {
		return false
	}
	tail := s[4:]
	if len(tail) != 16 && len(tail) != 64 {
		return false
	}
	for _, c := range []byte(tail) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// ValidateTerms is state-independent. It does not collapse a long address to
// the legacy 16-hex form and it does not check the escrow remainder.
func (b Body) ValidateTerms() error {
	bad := func() error { return errors.New("escrowclosev2: invalid terms") }
	if !identifier(b.OperationID, 128) || !identifier(b.CampaignID, 256) || !address(b.DebitAddress) {
		return bad()
	}
	if b.PayerAddress != "" && !address(b.PayerAddress) {
		return bad()
	}
	for _, n := range []uint64{b.RefundUnits, b.RunsRefundUnits, b.BountyRefundUnits} {
		if n > math.MaxInt64 {
			return bad()
		}
	}
	if b.RunsRefundUnits > math.MaxInt64-b.BountyRefundUnits || b.RunsRefundUnits+b.BountyRefundUnits != b.RefundUnits {
		return bad()
	}
	return nil
}

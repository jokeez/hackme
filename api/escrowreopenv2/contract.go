// Package escrowreopenv2 defines the canonical fuzz_escrow_reopen_v2 body.
// The kind stays unregistered until the same future activation as close v2.
// Historical fuzz_escrow_reopen_v1 replay is a separate path.
package escrowreopenv2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
)

const Kind = "fuzz_escrow_reopen_v2"
const MaxBodyBytes = 4096

// Body re-locks the unpaid run pool. It names the stored debit and payer
// exactly and does not collapse a long address to the legacy 16-hex form.
type Body struct {
	OperationID  string `json:"operation_id"`
	CampaignID   string `json:"campaign_id"`
	DebitUnits   uint64 `json:"debit_units"`
	DebitAddress string `json:"debit_address"`
	PayerAddress string `json:"payer_address"`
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
		return nil, errors.New("escrowreopenv2: non-roundtrippable string")
	}
	if len(raw) > MaxBodyBytes {
		return nil, errors.New("escrowreopenv2: body too large")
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
		return b, errors.New("escrowreopenv2: body size")
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return Body{}, err
	}
	canonical, err := b.CanonicalJSON()
	if err != nil {
		return Body{}, err
	}
	if !bytes.Equal(raw, canonical) {
		return Body{}, errors.New("escrowreopenv2: noncanonical body")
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

// ValidateTerms is state-independent. The kernel checks the unpaid remainder.
func (b Body) ValidateTerms() error {
	bad := func() error { return errors.New("escrowreopenv2: invalid terms") }
	if !identifier(b.OperationID, 128) || !identifier(b.CampaignID, 256) || !address(b.DebitAddress) {
		return bad()
	}
	if b.PayerAddress != "" && !address(b.PayerAddress) {
		return bad()
	}
	if b.DebitUnits == 0 || b.DebitUnits > math.MaxInt64 {
		return bad()
	}
	return nil
}

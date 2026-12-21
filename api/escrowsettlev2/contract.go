// Package escrowsettlev2 defines the canonical fuzz_escrow_settle_v2 body.
// The kind stays unregistered until the same future activation as close v2.
// Historical fuzz_settle_v1 replay is a separate path.
package escrowsettlev2

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
)

const Kind = "fuzz_escrow_settle_v2"
const MaxBodyBytes = 4096

// Body commits the miner credit and the platform fee. Apply rejects a body
// whose amounts differ from the canonical quote. It does not shrink the pay.
type Body struct {
	OperationID  string `json:"operation_id"`
	EventID      string `json:"event_id"`
	SettleKind   string `json:"settle_kind"`
	CampaignID   string `json:"campaign_id"`
	MinerAddress string `json:"miner_address"`
	Severity     string `json:"severity"`
	PayUnits     uint64 `json:"pay_units"`
	FeeUnits     uint64 `json:"fee_units"`
	FloorBPS     int    `json:"floor_bps"`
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
		return nil, errors.New("escrowsettlev2: non-roundtrippable string")
	}
	if len(raw) > MaxBodyBytes {
		return nil, errors.New("escrowsettlev2: body too large")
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
		return b, errors.New("escrowsettlev2: body size")
	}
	if err := json.Unmarshal(raw, &b); err != nil {
		return Body{}, err
	}
	canonical, err := b.CanonicalJSON()
	if err != nil {
		return Body{}, err
	}
	if !bytes.Equal(raw, canonical) {
		return Body{}, errors.New("escrowsettlev2: noncanonical body")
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

// eventIdentifier accepts the live settle key `outbox:<campaign>:<id>`.
// Operation and campaign ids stay on the stricter identifier charset.
func eventIdentifier(s string, max int) bool {
	if len(s) == 0 || len(s) > max {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == ':') {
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

// ValidateTerms checks the wire contract only. Finalize and close are not
// settle kinds; those refunds use fuzz_escrow_close_v2.
func (b Body) ValidateTerms() error {
	bad := func() error { return errors.New("escrowsettlev2: invalid terms") }
	if !identifier(b.OperationID, 128) || !eventIdentifier(b.EventID, 192) || !identifier(b.CampaignID, 256) || !address(b.MinerAddress) {
		return bad()
	}
	if b.PayUnits == 0 || b.PayUnits > math.MaxInt64 || b.FeeUnits > math.MaxInt64 {
		return bad()
	}
	switch b.SettleKind {
	case "run":
		if b.Severity != "" || b.FloorBPS != 0 || b.FeeUnits != 0 {
			return bad()
		}
	case "run_floor":
		if b.Severity != "" || b.FloorBPS < 1 || b.FloorBPS > 10000 || b.FeeUnits != 0 {
			return bad()
		}
	case "finding", "bounty":
		if b.FloorBPS != 0 || (b.Severity != "medium" && b.Severity != "high" && b.Severity != "critical") {
			return bad()
		}
	case "crash_bonus", "unique_crash":
		if b.Severity != "" || b.FloorBPS != 0 || b.FeeUnits != 0 {
			return bad()
		}
	default:
		return bad()
	}
	return nil
}

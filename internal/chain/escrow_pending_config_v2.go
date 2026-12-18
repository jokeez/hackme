package chain

// Sealed local work payload bound at pending admission. Not part of the
// canonical escrowv2 body: after inclusion the catalog may have moved on, so
// the hub must keep the exact bytes it admitted under.
import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
)

const (
	escrowPendingConfigKind      = "local_fuzz_escrow_pending_config_v1"
	escrowPendingConfigMaxBytes  = 65536
	escrowCampaignAwaitingLaunch = "awaiting_launch"
	escrowCampaignPendingEscrow  = "pending_escrow"
)

var errEscrowPendingConfig = errors.New("chain: escrow pending config invalid")

// escrowPendingWorkV2 is the immutable local work description for one operation.
// Declaration order is the canonical JSON field order.
type escrowPendingWorkV2 struct {
	CampaignType string          `json:"campaign_type"`
	Title        string          `json:"title"`
	TargetRef    string          `json:"target_ref"`
	TaskID       string          `json:"task_id"`
	Config       json.RawMessage `json:"config"`
}

func (w escrowPendingWorkV2) validate() error {
	if strings.TrimSpace(w.CampaignType) == "" || strings.TrimSpace(w.CampaignType) != w.CampaignType {
		return errEscrowPendingConfig
	}
	if strings.TrimSpace(w.Title) != w.Title || strings.TrimSpace(w.TargetRef) != w.TargetRef || strings.TrimSpace(w.TaskID) != w.TaskID {
		return errEscrowPendingConfig
	}
	if len(w.CampaignType) > 64 || len(w.Title) > 256 || len(w.TargetRef) > 512 || len(w.TaskID) > 128 {
		return errEscrowPendingConfig
	}
	if len(w.Config) < 2 || w.Config[0] != '{' || w.Config[len(w.Config)-1] != '}' {
		return errEscrowPendingConfig
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(w.Config, &obj); err != nil {
		return errEscrowPendingConfig
	}
	// Reject alternate encodings of the same object (spaces, key reordering).
	compact, err := json.Marshal(obj)
	if err != nil || string(compact) != string(w.Config) {
		return errEscrowPendingConfig
	}
	return nil
}

func (w escrowPendingWorkV2) seal() (raw []byte, hash string, err error) {
	if err := w.validate(); err != nil {
		return nil, "", err
	}
	raw, err = json.Marshal(w)
	if err != nil {
		return nil, "", err
	}
	if !utf8.Valid(raw) || len(raw) > escrowPendingConfigMaxBytes {
		return nil, "", errEscrowPendingConfig
	}
	var roundtrip escrowPendingWorkV2
	if err := json.Unmarshal(raw, &roundtrip); err != nil {
		return nil, "", err
	}
	again, err := json.Marshal(roundtrip)
	if err != nil || string(again) != string(raw) {
		return nil, "", errEscrowPendingConfig
	}
	sum := sha256.Sum256(append([]byte(escrowPendingConfigKind+"\x1f"), raw...))
	return raw, hex.EncodeToString(sum[:]), nil
}

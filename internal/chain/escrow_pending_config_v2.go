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

// splitEscrowPendingCorpus removes seed_byte_corpus from the sealed work config.
// Hunt create merges ranked libFuzzer seeds into the campaign row, and those hex
// seeds routinely exceed the 64KiB pending-config cap. The corpus stays on the
// campaign row and is restored after projection; it is not part of the sealed
// admission bytes.
func splitEscrowPendingCorpus(raw []byte) (slim []byte, corpus json.RawMessage, err error) {
	if len(raw) == 0 {
		return raw, nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, nil, errEscrowPendingConfig
	}
	corpus = obj["seed_byte_corpus"]
	if len(corpus) == 0 {
		return raw, nil, nil
	}
	delete(obj, "seed_byte_corpus")
	slim, err = json.Marshal(obj)
	if err != nil {
		return nil, nil, errEscrowPendingConfig
	}
	return slim, corpus, nil
}

func restoreEscrowPendingCorpus(sealed []byte, prior string) ([]byte, error) {
	if strings.TrimSpace(prior) == "" {
		return sealed, nil
	}
	var priorObj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(prior), &priorObj); err != nil || priorObj == nil {
		return sealed, nil
	}
	corpus := priorObj["seed_byte_corpus"]
	if len(corpus) == 0 {
		return sealed, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(sealed, &obj); err != nil || obj == nil {
		return nil, errEscrowPendingConfig
	}
	if existing := obj["seed_byte_corpus"]; len(existing) > 0 {
		return sealed, nil
	}
	obj["seed_byte_corpus"] = corpus
	out, err := json.Marshal(obj)
	if err != nil {
		return nil, errEscrowPendingConfig
	}
	return out, nil
}

func escrowProjectedConfigMatches(campaignCfg, sealed string) bool {
	if campaignCfg == sealed {
		return true
	}
	restored, err := restoreEscrowPendingCorpus([]byte(sealed), campaignCfg)
	return err == nil && string(restored) == campaignCfg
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

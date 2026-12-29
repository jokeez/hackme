package poolfuzz

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// SubmitSignPayload is the canonical body for ed25519 fuzz work submit signatures.
type SubmitSignPayload struct {
	WorkerID        string `json:"worker_id"`
	CampaignID      string `json:"campaign_id"`
	ItemID          int64  `json:"item_id"`
	InputN          uint64 `json:"input_n"`
	ActualInput     uint64 `json:"actual_input"`
	InputBytesHex   string `json:"input_bytes_hex,omitempty"`
	CheckResult     int32  `json:"check_result"`
	SubmitNonce     uint64 `json:"submit_nonce"`
	SegmentExecDone int    `json:"segment_exec_done,omitempty"`
	DurationMS      int    `json:"duration_ms,omitempty"`
	EdgesTouched    int    `json:"edges_touched,omitempty"`
	EdgesTouchedOK  bool   `json:"edges_touched_ok,omitempty"`
}

// CanonicalSubmitBytes returns deterministic JSON for hybrid signature verification.
func CanonicalSubmitBytes(p SubmitSignPayload) []byte {
	p.WorkerID = strings.TrimSpace(p.WorkerID)
	p.CampaignID = strings.TrimSpace(p.CampaignID)
	b, _ := json.Marshal(p)
	return b
}

// CanonicalSubmitBytesLegacy omits duration/edges (pre-hygiene-floor binding).
// Used only as a one-release rolling-deploy fallback while workers upgrade.
func CanonicalSubmitBytesLegacy(p SubmitSignPayload) []byte {
	p.DurationMS = 0
	p.EdgesTouched = 0
	p.EdgesTouchedOK = false
	return CanonicalSubmitBytes(p)
}

// ReleaseSignPayload is the canonical body for ed25519 fuzz lease-release PoP
// (AZ 2026-11-15: unsigned pubkey alone must not free another worker's lease).
type ReleaseSignPayload struct {
	WorkerID     string `json:"worker_id"`
	CampaignID   string `json:"campaign_id"`
	ItemID       int64  `json:"item_id"`
	ReleaseNonce uint64 `json:"release_nonce"`
}

// CanonicalReleaseBytes returns deterministic JSON for hybrid release signatures.
func CanonicalReleaseBytes(p ReleaseSignPayload) []byte {
	p.WorkerID = strings.TrimSpace(p.WorkerID)
	p.CampaignID = strings.TrimSpace(p.CampaignID)
	b, _ := json.Marshal(p)
	return b
}

// CorpusSignPayload binds a corpus/catalog request to the worker key.
// PayloadSHA256 covers the route body so a signature cannot be replayed onto
// different seeds, crashes, or catalog bytes.
type CorpusSignPayload struct {
	Route         string `json:"route"`
	WorkerID      string `json:"worker_id"`
	CampaignID    string `json:"campaign_id"`
	ItemID        int64  `json:"item_id"`
	CorpusNonce   uint64 `json:"corpus_nonce"`
	PayloadSHA256 string `json:"payload_sha256"`
}

// CanonicalCorpusBytes returns deterministic JSON for corpus/catalog PoP.
func CanonicalCorpusBytes(p CorpusSignPayload) []byte {
	p.Route = strings.TrimSpace(p.Route)
	p.WorkerID = strings.TrimSpace(p.WorkerID)
	p.CampaignID = strings.TrimSpace(p.CampaignID)
	p.PayloadSHA256 = strings.ToLower(strings.TrimSpace(p.PayloadSHA256))
	b, _ := json.Marshal(p)
	return b
}

// CorpusPayloadSHA256 hashes the canonical route payload bound by CorpusSignPayload.
func CorpusPayloadSHA256(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CorpusDeltaSeedSign is the signed seed object for corpus_delta.
type CorpusDeltaSeedSign struct {
	InputU64   uint64 `json:"input_u64"`
	InputBytes string `json:"input_bytes"`
	Energy     int    `json:"energy"`
	Edge       int    `json:"edge"`
	Path       int    `json:"path"`
}

// CorpusDeltaSignBody is the payload hashed into a corpus_delta signature.
type CorpusDeltaSignBody struct {
	Namespace     string                `json:"namespace"`
	HuntEngine    string                `json:"hunt_engine"`
	EngineVersion string                `json:"engine_version"`
	Seeds         []CorpusDeltaSeedSign `json:"seeds"`
	Crashes       []string              `json:"crashes"`
}

// CatalogPublishSeedSign is one catalog_publish seed.
type CatalogPublishSeedSign struct {
	InputBytes string `json:"input_bytes"`
}

// CatalogPublishSignBody is the payload hashed into a catalog_publish signature.
type CatalogPublishSignBody struct {
	Seeds []CatalogPublishSeedSign `json:"seeds"`
}

// CatalogSeedsSignBody is the payload hashed into a catalog_seeds signature.
type CatalogSeedsSignBody struct {
	HaveGen string `json:"have_gen"`
	InputN  uint64 `json:"input_n"`
}

// CorpusSnapshotSignBody is the empty payload hashed into a corpus_snapshot signature.
type CorpusSnapshotSignBody struct{}

// HarnessFetchSignBody binds a hunt harness GET to the published hash.
type HarnessFetchSignBody struct {
	HarnessHash string `json:"harness_hash"`
}

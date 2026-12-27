package workerfuzzloop

import (
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync/atomic"
	"time"

	"hackme/internal/poolfuzz"
)

var corpusNonceSeq atomic.Uint64

func nextCorpusNonce() uint64 {
	n := corpusNonceSeq.Add(1)
	now := uint64(time.Now().UnixNano())
	if now > n {
		return now
	}
	return n
}

func attachCorpusPoP(body map[string]any, route, workerID, campaignID string, itemID int64, payload any, priv ed25519.PrivateKey, pubHex, minerAddr string) {
	if body == nil || len(priv) == 0 {
		return
	}
	nonce := nextCorpusNonce()
	pubHex = strings.TrimSpace(pubHex)
	if pubHex == "" && len(priv) == ed25519.PrivateKeySize {
		pubHex = hex.EncodeToString(priv.Public().(ed25519.PublicKey))
	}
	signBody := poolfuzz.CanonicalCorpusBytes(poolfuzz.CorpusSignPayload{
		Route: route, WorkerID: workerID, CampaignID: campaignID, ItemID: itemID,
		CorpusNonce: nonce, PayloadSHA256: poolfuzz.CorpusPayloadSHA256(payload),
	})
	body["miner_pubkey"] = pubHex
	if strings.TrimSpace(minerAddr) != "" {
		body["miner_address"] = strings.TrimSpace(minerAddr)
	}
	body["miner_sig"] = hex.EncodeToString(ed25519.Sign(priv, signBody))
	body["miner_sig_alg"] = "ed25519"
	body["corpus_nonce"] = nonce
}

func jsonString(v any) string {
	s, _ := v.(string)
	return s
}

func jsonU64(v any) uint64 {
	switch x := v.(type) {
	case uint64:
		return x
	case int:
		return uint64(x)
	case int64:
		return uint64(x)
	case float64:
		return uint64(x)
	case json.Number:
		n, _ := x.Int64()
		return uint64(n)
	default:
		return 0
	}
}

func jsonInt(v any) int {
	return int(jsonU64(v))
}

package main

import (
	"crypto/ed25519"
	"encoding/hex"
	"strconv"
	"strings"

	"hackme/internal/chain"
)

type fuzzSubmitAuth struct {
	WorkerID     string
	MinerAddress string
	MinerPubKey  string
	MinerSig     string
	MinerSigAlg  string
	SubmitNonce  uint64
}

func validMinerPayoutAddress(addr string) bool {
	return chain.IsValidAddress(canonicalMinerAddress(addr))
}

func fuzzPayoutAndNonce(pubHex, addr string) (payout, nonceAddr string, ok bool) {
	nonceAddr, ok = deriveAddressFromPubHex(pubHex)
	if !ok {
		return "", "", false
	}
	payout, ok = payoutAddressForMiner(pubHex, addr)
	if !ok {
		return "", "", false
	}
	return payout, nonceAddr, true
}

// validateFuzzHybridSignature binds miner_address to ed25519 proof-of-possession (same model as PoH submit).
// Any non-empty miner_address for escrow payout requires hybrid PoP (B4 fail-closed).
// M1: signature checks only — nonce is committed via commitFuzzHybridNonce after work accept.
func (m *workManager) validateFuzzHybridSignature(auth fuzzSubmitAuth, body []byte) (ok bool, reason string, payoutAddr string) {
	addr := strings.TrimSpace(auth.MinerAddress)
	if addr != "" && !validMinerPayoutAddress(addr) {
		return false, "invalid_miner_address", ""
	}
	if m == nil || !m.hybridSignerEnabled {
		if addr != "" {
			return false, "hybrid_required_for_payout", ""
		}
		return true, "", ""
	}
	pubHex := strings.TrimSpace(auth.MinerPubKey)
	sigHex := strings.TrimSpace(auth.MinerSig)
	hasSig := !(pubHex == "" && sigHex == "" && auth.SubmitNonce == 0)
	if !hasSig {
		// Unsigned payout address is never allowed (even when STRICT=0).
		if addr != "" || m.hybridSignerStrict {
			return false, "signature_required", ""
		}
		return true, "", ""
	}
	if pubHex == "" || sigHex == "" || auth.SubmitNonce == 0 {
		return false, "missing_signature_fields", ""
	}
	alg := strings.TrimSpace(strings.ToLower(auth.MinerSigAlg))
	if alg == "" {
		alg = "ed25519"
	}
	if alg != "ed25519" {
		return false, "unsupported_sig_alg", ""
	}
	payout, nonceAddr, okAddr := fuzzPayoutAndNonce(pubHex, addr)
	if !okAddr {
		if _, validPub := deriveAddressFromPubHex(pubHex); !validPub {
			return false, "invalid_pubkey", ""
		}
		return false, "pubkey_address_mismatch", ""
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false, "invalid_signature", ""
	}
	pub, _ := hex.DecodeString(pubHex)
	if !ed25519.Verify(ed25519.PublicKey(pub), body, sig) {
		return false, "invalid_signature", ""
	}
	// Same mutex as PoH submit — concurrent map reads without it panic under load.
	m.mu.Lock()
	defer m.mu.Unlock()
	if maxNonce, ok := m.signedSubmitNonceMax[nonceAddr]; ok && auth.SubmitNonce <= maxNonce {
		return false, "replay", ""
	}
	nonceKey := nonceAddr + ":fuzz:" + strconv.FormatUint(auth.SubmitNonce, 10)
	if _, exists := m.acceptedSubmitNonces[nonceKey]; exists {
		return false, "replay", ""
	}
	// Validate-only: do not burn nonce / update max until commitFuzzHybridNonce after Submit OK.
	return true, "", payout
}

// commitFuzzHybridNonce records a fuzz submit nonce after the work item was accepted.
func (m *workManager) commitFuzzHybridNonce(derived string, submitNonce uint64) {
	if m == nil || derived == "" || submitNonce == 0 {
		return
	}
	derived = payoutNonceAddr(derived)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.acceptedSubmitNonces == nil {
		m.acceptedSubmitNonces = make(map[string]struct{})
	}
	if m.signedSubmitNonceMax == nil {
		m.signedSubmitNonceMax = make(map[string]uint64)
	}
	nonceKey := derived + ":fuzz:" + strconv.FormatUint(submitNonce, 10)
	if len(m.acceptedSubmitNonces) >= m.maxDedupEntries && m.maxDedupEntries > 0 {
		for k := range m.acceptedSubmitNonces {
			delete(m.acceptedSubmitNonces, k)
			break
		}
	}
	m.acceptedSubmitNonces[nonceKey] = struct{}{}
	if submitNonce > m.signedSubmitNonceMax[derived] {
		m.signedSubmitNonceMax[derived] = submitNonce
	}
	m.lastSignedMiner = derived
}

// validateFuzzReleaseSignature is PoP for /api/fuzz/work/release (AZ lease-release).
// Nonce lane is separate from submit (:fuzz-rel:) so release/submit nonces never collide.
func (m *workManager) validateFuzzReleaseSignature(auth fuzzSubmitAuth, body []byte) (ok bool, reason string, payoutAddr string) {
	addr := strings.TrimSpace(auth.MinerAddress)
	if addr != "" && !validMinerPayoutAddress(addr) {
		return false, "invalid_miner_address", ""
	}
	if m == nil || !m.hybridSignerEnabled {
		if addr != "" {
			return false, "hybrid_required_for_payout", ""
		}
		return true, "", ""
	}
	pubHex := strings.TrimSpace(auth.MinerPubKey)
	sigHex := strings.TrimSpace(auth.MinerSig)
	hasSig := !(pubHex == "" && sigHex == "" && auth.SubmitNonce == 0)
	if !hasSig {
		if addr != "" || m.hybridSignerStrict || m.claimRequirePubKey {
			return false, "signature_required", ""
		}
		return true, "", ""
	}
	if pubHex == "" || sigHex == "" || auth.SubmitNonce == 0 {
		return false, "missing_signature_fields", ""
	}
	alg := strings.TrimSpace(strings.ToLower(auth.MinerSigAlg))
	if alg == "" {
		alg = "ed25519"
	}
	if alg != "ed25519" {
		return false, "unsupported_sig_alg", ""
	}
	payout, nonceAddr, okAddr := fuzzPayoutAndNonce(pubHex, addr)
	if !okAddr {
		if _, validPub := deriveAddressFromPubHex(pubHex); !validPub {
			return false, "invalid_pubkey", ""
		}
		return false, "pubkey_address_mismatch", ""
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false, "invalid_signature", ""
	}
	pub, _ := hex.DecodeString(pubHex)
	if !ed25519.Verify(ed25519.PublicKey(pub), body, sig) {
		return false, "invalid_signature", ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	nonceKey := nonceAddr + ":fuzz-rel:" + strconv.FormatUint(auth.SubmitNonce, 10)
	if _, exists := m.acceptedSubmitNonces[nonceKey]; exists {
		return false, "replay", ""
	}
	return true, "", payout
}

// commitFuzzReleaseNonce burns a release PoP nonce after a successful lease release.
func (m *workManager) commitFuzzReleaseNonce(derived string, releaseNonce uint64) {
	if m == nil || derived == "" || releaseNonce == 0 {
		return
	}
	derived = payoutNonceAddr(derived)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.acceptedSubmitNonces == nil {
		m.acceptedSubmitNonces = make(map[string]struct{})
	}
	nonceKey := derived + ":fuzz-rel:" + strconv.FormatUint(releaseNonce, 10)
	if len(m.acceptedSubmitNonces) >= m.maxDedupEntries && m.maxDedupEntries > 0 {
		for k := range m.acceptedSubmitNonces {
			delete(m.acceptedSubmitNonces, k)
			break
		}
	}
	m.acceptedSubmitNonces[nonceKey] = struct{}{}
	m.lastSignedMiner = derived
}

// validateFuzzCorpusSignature is PoP for corpus_delta / catalog / snapshot.
// Nonce lane is separate from submit and release.
// Paid/hub/coordinator corpus routes fail closed when hybrid/PoP is off: an
// unsigned body with no miner address must not write or read lease corpus.
// The nonce is reserved here, under the same lock as the replay check, so two
// in-flight copies of one signed request cannot both pass.
func (m *workManager) validateFuzzCorpusSignature(auth fuzzSubmitAuth, body []byte) (ok bool, reason string, payoutAddr string) {
	addr := strings.TrimSpace(auth.MinerAddress)
	if addr != "" && !validMinerPayoutAddress(addr) {
		return false, "invalid_miner_address", ""
	}
	if m == nil || !m.hybridSignerEnabled {
		return false, "signature_required", ""
	}
	pubHex := strings.TrimSpace(auth.MinerPubKey)
	sigHex := strings.TrimSpace(auth.MinerSig)
	hasSig := !(pubHex == "" && sigHex == "" && auth.SubmitNonce == 0)
	if !hasSig {
		if addr != "" || m.hybridSignerStrict || m.claimRequirePubKey || m.hybridSignerEnabled {
			return false, "signature_required", ""
		}
		return true, "", ""
	}
	if pubHex == "" || sigHex == "" || auth.SubmitNonce == 0 {
		return false, "missing_signature_fields", ""
	}
	alg := strings.TrimSpace(strings.ToLower(auth.MinerSigAlg))
	if alg == "" {
		alg = "ed25519"
	}
	if alg != "ed25519" {
		return false, "unsupported_sig_alg", ""
	}
	payout, nonceAddr, okAddr := fuzzPayoutAndNonce(pubHex, addr)
	if !okAddr {
		if _, validPub := deriveAddressFromPubHex(pubHex); !validPub {
			return false, "invalid_pubkey", ""
		}
		return false, "pubkey_address_mismatch", ""
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return false, "invalid_signature", ""
	}
	pub, _ := hex.DecodeString(pubHex)
	if !ed25519.Verify(ed25519.PublicKey(pub), body, sig) {
		return false, "invalid_signature", ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.reserveCorpusNonceLocked(nonceAddr, auth.SubmitNonce) {
		return false, "replay", ""
	}
	return true, "", payout
}

// reserveCorpusNonceLocked burns a corpus nonce before the side effect. Caller holds m.mu.
func (m *workManager) reserveCorpusNonceLocked(derived string, corpusNonce uint64) bool {
	if m == nil || derived == "" || corpusNonce == 0 {
		return false
	}
	derived = payoutNonceAddr(derived)
	if m.acceptedSubmitNonces == nil {
		m.acceptedSubmitNonces = make(map[string]struct{})
	}
	nonceKey := derived + ":fuzz-corpus:" + strconv.FormatUint(corpusNonce, 10)
	if _, exists := m.acceptedSubmitNonces[nonceKey]; exists {
		return false
	}
	if len(m.acceptedSubmitNonces) >= m.maxDedupEntries && m.maxDedupEntries > 0 {
		for k := range m.acceptedSubmitNonces {
			delete(m.acceptedSubmitNonces, k)
			break
		}
	}
	m.acceptedSubmitNonces[nonceKey] = struct{}{}
	m.lastSignedMiner = derived
	return true
}

func (m *workManager) commitFuzzCorpusNonce(derived string, corpusNonce uint64) {
	if m == nil || derived == "" || corpusNonce == 0 {
		return
	}
	// Idempotent: validate already reserved the nonce. Keep the commit call so
	// a future handler that skipped reserve still records the burn after success.
	m.mu.Lock()
	defer m.mu.Unlock()
	_ = m.reserveCorpusNonceLocked(derived, corpusNonce)
}

package main

// Publishing to the public pool instead of the caller's own Orders node.
//
// `-publish-target node` (the default, unchanged) posts to /api/ci/dig on a node the
// customer runs themselves. That is the only path phase 2 shipped, and it is why CI
// integration never became a one-liner: it asks a customer to operate a node before they
// can fuzz one pull request.
//
// `-publish-target pool` posts to /api/orders/pool/dig on the pool, billed against the
// prepaid balance of an HMC wallet the customer funded. The pool requires an Ed25519
// owner proof for that wallet, which a CI runner must never hold — so it signs with a
// *publish delegate*: a separate key the customer registered once from their own machine
// and which may do exactly one thing, create a pool Dig order, under a daily HMC cap the
// customer set and can revoke.
//
// Both secrets arrive by environment, never argv: a runner's process list is readable by
// anything else in the job.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

const (
	// publishTokenEnv is the pool's fleet publish token. It says which client may ask;
	// on its own it cannot spend anything, because the owner proof is what binds a
	// request to a wallet.
	publishTokenEnv = "HACKME_ORDERS_PUBLISH_TOKEN"
	// delegateKeyEnv is the publish delegate's Ed25519 private key, hex. Either a
	// 32-byte seed (64 chars) or a full 64-byte key (128 chars).
	delegateKeyEnv = "HACKME_ORDERS_DELEGATE_KEY"

	publishTargetNode = "node"
	publishTargetPool = "pool"
)

type poolPublishCreds struct {
	OwnerRef     string
	PublishToken string
	DelegateKey  ed25519.PrivateKey
}

// parseDelegateKey accepts a seed or a full private key and refuses anything else. It
// never includes the value in an error.
func parseDelegateKey(s string) (ed25519.PrivateKey, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return nil, fmt.Errorf("%w: %s is required for -publish-target pool", errUsage, delegateKeyEnv)
	}
	raw, err := hex.DecodeString(s)
	if err != nil {
		return nil, fmt.Errorf("%w: %s must be hex", errUsage, delegateKeyEnv)
	}
	switch len(raw) {
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(raw), nil
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(raw), nil
	default:
		return nil, fmt.Errorf("%w: %s must be a 32-byte seed or a 64-byte private key in hex",
			errUsage, delegateKeyEnv)
	}
}

func poolCredsFromEnv(ownerRef string, getenv func(string) string) (poolPublishCreds, error) {
	var c poolPublishCreds
	c.OwnerRef = strings.TrimSpace(ownerRef)
	if c.OwnerRef == "" {
		return c, fmt.Errorf("%w: -owner-ref is required for -publish-target pool", errUsage)
	}
	c.PublishToken = strings.TrimSpace(getenv(publishTokenEnv))
	if c.PublishToken == "" {
		return c, fmt.Errorf("%w: %s is required for -publish-target pool", errUsage, publishTokenEnv)
	}
	key, err := parseDelegateKey(getenv(delegateKeyEnv))
	if err != nil {
		return c, err
	}
	c.DelegateKey = key
	return c, nil
}

// ownerProofMessage must stay byte-identical to the server's
// ordersPoolOwnerProofMessage; the signature is worthless otherwise.
func ownerProofMessage(owner string, ts int64) []byte {
	return []byte(fmt.Sprintf("hackme-orders-pool-owner-v1\n%s\n%d", strings.TrimSpace(owner), ts))
}

// ownerProofMessageV2 must stay byte-identical to the server's
// ordersPoolOwnerProofMessageV2; the signature is worthless otherwise. It binds the exact
// method+path and a per-request nonce so one proof cannot be replayed to another endpoint.
func ownerProofMessageV2(owner, method, path, nonce string, ts int64) []byte {
	return []byte(fmt.Sprintf("hackme-orders-pool-owner-v2\n%s\n%s\n%s\n%s\n%d",
		strings.TrimSpace(owner), strings.ToUpper(strings.TrimSpace(method)),
		strings.TrimSpace(path), strings.ToLower(strings.TrimSpace(nonce)), ts))
}

func newOwnerProofNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// proofHeaders signs a fresh v2 proof bound to this method+path. The server's window is
// five minutes and the nonce is single-use, so these are generated per request.
func (c poolPublishCreds) proofHeaders(method, path string) (map[string]string, error) {
	ts := time.Now().Unix()
	nonce, err := newOwnerProofNonce()
	if err != nil {
		return nil, err
	}
	pub := c.DelegateKey.Public().(ed25519.PublicKey)
	return map[string]string{
		"Authorization":                "Bearer " + c.PublishToken,
		"X-Hackme-Orders-Owner-Ref":    c.OwnerRef,
		"X-Hackme-Orders-Owner-PubKey": hex.EncodeToString(pub),
		"X-Hackme-Orders-Owner-Sig":    hex.EncodeToString(ed25519.Sign(c.DelegateKey, ownerProofMessageV2(c.OwnerRef, method, path, nonce, ts))),
		"X-Hackme-Orders-Owner-Ts":     strconv.FormatInt(ts, 10),
		"X-Hackme-Orders-Owner-Nonce":  nonce,
	}, nil
}

type prepaidStatus struct {
	OK           bool    `json:"ok"`
	OwnerRef     string  `json:"owner_ref"`
	SpendableHMC float64 `json:"spendable_hmc"`
}

// poolPrepaid reads what the wallet can still spend. This runs before the create so a
// customer whose balance ran out gets a sentence that says so, instead of whatever the
// escrow layer would have said once the order was half-made.
func poolPrepaid(ctx context.Context, c *gateClient, creds poolPublishCreds) (prepaidStatus, error) {
	var out prepaidStatus
	hdrs, err := creds.proofHeaders(http.MethodGet, "/api/orders/pool/prepaid")
	if err != nil {
		return out, err
	}
	b, err := c.doPoolRequest(ctx, http.MethodGet, "/api/orders/pool/prepaid", hdrs, nil)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return out, fmt.Errorf("GET /api/orders/pool/prepaid: bad JSON: %v", err)
	}
	return out, nil
}

// doPoolRequest is publishDig's request discipline for the pool routes: no redirect is
// followed (the proof and the token must never go cross-origin), the body is capped, and
// a failure quotes at most a hint of the response.
func (c *gateClient) doPoolRequest(ctx context.Context, method, path string, headers map[string]string, payload any) ([]byte, error) {
	var bodyReader io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	u := *c.base
	u.Path = c.base.Path + path
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bodyReader)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		if strings.ContainsAny(v, "\r\n") {
			return nil, fmt.Errorf("%w: header %s contains a line break", errUsage, k)
		}
		req.Header.Set(k, v)
	}
	res, err := c.http.Do(req)
	if err != nil {
		if method == http.MethodPost {
			return nil, fmt.Errorf("%s %s: %v (not retried: the order may or may not exist, check your balance)", method, path, err)
		}
		return nil, fmt.Errorf("%w: %s %s: %v", errTransient, method, path, err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxAPIBody+1))
	if err != nil {
		return nil, fmt.Errorf("%s %s: %v", method, path, err)
	}
	if len(b) > maxAPIBody {
		return nil, fmt.Errorf("%s %s: response larger than %d bytes", method, path, maxAPIBody)
	}
	switch {
	case res.StatusCode == http.StatusOK:
		return b, nil
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return nil, fmt.Errorf("%s %s: HTTP %d redirect refused (the owner proof is never sent cross-origin)", method, path, res.StatusCode)
	case method == http.MethodGet && (res.StatusCode == http.StatusTooManyRequests || res.StatusCode >= 500):
		return nil, fmt.Errorf("%w: %s %s: HTTP %d", errTransient, method, path, res.StatusCode)
	default:
		return nil, fmt.Errorf("%s %s: HTTP %d %s", method, path, res.StatusCode, shortText(b, 300))
	}
}

// idempotencyKey is what makes a Re-run after a lost response return the first order
// instead of paying for a second one.
//
// GITHUB_RUN_ID is deliberately in it and GITHUB_RUN_ATTEMPT deliberately is not: a
// re-run of the same run keeps the id and increments the attempt, which is exactly the
// case this protects. The guard hash and the package are in it too, so editing the guard
// or asking for a bigger package is a new order rather than a replay of the old one.
//
// Outside Actions there is no run id; then there is no key and the server behaves as it
// did before.
func idempotencyKey(getenv func(string) string, body ciDigBody, wasmSHA256 string) string {
	run := strings.TrimSpace(getenv("GITHUB_RUN_ID"))
	if run == "" {
		return ""
	}
	parts := []string{
		"hackme-fuzz-action-v1",
		strings.TrimSpace(getenv("GITHUB_REPOSITORY")),
		run,
		strings.TrimSpace(body.DigPackage),
		strings.TrimSpace(wasmSHA256),
		strings.TrimSpace(body.DigPreset),
		strings.TrimSpace(body.GuardPack),
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// publishPoolDig creates one pool Dig order billed to the owner's prepaid balance.
func publishPoolDig(ctx context.Context, c *gateClient, creds poolPublishCreds, body ciDigBody, budgetHMC float64) (*ciDigResp, error) {
	if budgetHMC <= 0 {
		return nil, fmt.Errorf("%w: the pool needs a package budget to bill and to apply the delegate's cap", errUsage)
	}
	st, err := poolPrepaid(ctx, c, creds)
	if err != nil {
		return nil, fmt.Errorf("prepaid status: %w", err)
	}
	if st.SpendableHMC+1e-9 < budgetHMC {
		return nil, fmt.Errorf("%w: wallet %s has %.8f HMC spendable, this %s order costs %.8f — fund Orders first",
			errUsage, creds.OwnerRef, st.SpendableHMC, body.DigPackage, budgetHMC)
	}

	payload := struct {
		ciDigBody
		BudgetHMC       float64 `json:"budget_hmc"`
		PoolDistributed bool    `json:"pool_distributed"`
	}{ciDigBody: body, BudgetHMC: budgetHMC, PoolDistributed: true}

	headers, err := creds.proofHeaders(http.MethodPost, "/api/orders/pool/dig")
	if err != nil {
		return nil, err
	}
	if k := idempotencyKey(os.Getenv, body, body.WasmCheckHex); k != "" {
		headers["Idempotency-Key"] = k
	} else {
		// Hub Dig requires a key. Outside Actions there is no run id, so send a
		// per-process key: the create is accepted, and a GitHub Re-run still uses
		// the stable run-id key above.
		var rnd [16]byte
		if _, err := rand.Read(rnd[:]); err != nil {
			return nil, err
		}
		headers["Idempotency-Key"] = hex.EncodeToString(rnd[:])
	}
	b, err := c.doPoolRequest(ctx, http.MethodPost, "/api/orders/pool/dig", headers, payload)
	if err != nil {
		return nil, err
	}
	var out ciDigResp
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("POST /api/orders/pool/dig: bad JSON: %v", err)
	}
	if !campaignIDRE.MatchString(out.CampaignID) || strings.Contains(out.CampaignID, "..") {
		return nil, fmt.Errorf("POST /api/orders/pool/dig: unexpected campaign_id %q", shortText([]byte(out.CampaignID), 80))
	}
	if strings.TrimSpace(out.ReportToken) == "" || strings.ContainsAny(out.ReportToken, "\r\n") {
		return nil, errors.New("POST /api/orders/pool/dig: no usable report token in the response")
	}
	return &out, nil
}

func normalizePublishTarget(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", publishTargetNode:
		return publishTargetNode, nil
	case publishTargetPool:
		return publishTargetPool, nil
	default:
		return "", fmt.Errorf("%w: -publish-target must be %q or %q", errUsage, publishTargetNode, publishTargetPool)
	}
}

// planBudgetHMC reads the package price the plan already resolved, so the number the
// pool is asked to bill is the same one the dry-run comment showed the reviewer.
func planBudgetHMC(p *Plan) float64 {
	if p == nil {
		return 0
	}
	if v, ok := p.Payload["budget_hmc"]; ok {
		switch n := v.(type) {
		case float64:
			return n
		case int:
			return float64(n)
		}
	}
	return 0
}

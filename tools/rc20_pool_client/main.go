// rc20_pool_client — signed hub pool Orders calls for live E2E (no secrets printed).
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"hackme/internal/chain"
	"hackme/internal/netutil"
	"hackme/internal/nodecrypto"
	"hackme/internal/poolsync"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: rc20_pool_client fund-confirm|dig|hunt|cancel|prepaid …")
		os.Exit(2)
	}
	cmd := os.Args[1]
	os.Args = append([]string{os.Args[0]}, os.Args[2:]...)

	dataDir := strings.TrimSpace(os.Getenv("HACKME_DATA_DIR"))
	hub := strings.TrimRight(strings.TrimSpace(os.Getenv("HACKME_ORDERS_HUB_URL")), "/")
	if hub == "" {
		hub = "https://hackme.tech"
	}
	if dataDir == "" {
		fatal("HACKME_DATA_DIR required")
	}
	signer, err := nodecrypto.Load(dataDir)
	if err != nil {
		fatal("signer: %v", err)
	}
	owner := chain.OrdersPrepaidNormalizeAddr(signer.Address())
	// Long Owner-Ref is accepted and full-hash bound; prepaid still keys the short form.
	if ref := strings.TrimSpace(os.Getenv("HACKME_ORDERS_OWNER_REF")); ref != "" {
		owner = ref
	} else if strings.EqualFold(strings.TrimSpace(os.Getenv("HACKME_ORDERS_OWNER_FORM")), "long") {
		owner = signer.LongAddress()
	}
	tok := poolsync.OrdersPublishToken()
	if tok == "" {
		fatal("publish token env missing")
	}

	switch cmd {
	case "fund-confirm":
		tx := flag.String("tx", "", "tx hash")
		amt := flag.Float64("amount-hmc", 0, "amount hmc")
		flag.Parse()
		if *tx == "" || *amt <= 0 {
			fatal("need -tx and -amount-hmc")
		}
		body, _ := json.Marshal(map[string]any{
			"tx_hash":      strings.TrimSpace(*tx),
			"amount_units": chain.HMCToUnits(*amt),
		})
		call(hub+"/api/orders/pool/fund/confirm", tok, owner, signer, body, "")
	case "dig":
		budget := flag.Float64("budget-hmc", 1, "budget")
		title := flag.String("title", "rc20-e2e", "title")
		pkg := flag.String("package", "scan", "dig package: scan|audit|deep")
		campaignIDFlag := flag.String("campaign-id", "", "client-stable campaign id")
		idemFlag := flag.String("idempotency-key", "", "Idempotency-Key reused on retry")
		flag.Parse()
		digPkg := strings.ToLower(strings.TrimSpace(*pkg))
		if digPkg == "" {
			digPkg = "scan"
		}
		preset := "scan_smoke"
		runs := 64
		depth := "wasm_only"
		switch digPkg {
		case "audit", "pro":
			digPkg = "audit"
			preset = "audit_secrets"
			runs = 256
			depth = "wasm_native"
			if *budget < 5 {
				*budget = 5
			}
		case "deep", "enterprise":
			digPkg = "deep"
			preset = ""
			runs = 2048
			depth = "bytes_corpus"
			if *budget < 40 {
				*budget = 40
			}
		default:
			digPkg = "scan"
		}
		campaignID, idemKey := poolCreateIdentity("campaign", *campaignIDFlag, *idemFlag, *title)
		payload := map[string]any{
			"title":            *title,
			"campaign_id":      campaignID,
			"dig_package":      digPkg,
			"budget_hmc":       *budget,
			"budget_runs":      runs,
			"pool_distributed": true,
			"create_poh_order": false,
			"payer_ref":        owner,
			"depth_tier":       depth,
		}
		if preset != "" {
			payload["dig_preset"] = preset
		}
		body, _ := json.Marshal(payload)
		call(hub+"/api/orders/pool/dig", tok, owner, signer, body, idemKey)
	case "hunt":
		budget := flag.Float64("budget-hmc", 20, "budget")
		title := flag.String("title", "rc20-hunt-e2e", "title")
		target := flag.String("target", "jsmn", "catalog target_id")
		shards := flag.Int("shards", 0, "budget shards (0 = package default)")
		engine := flag.String("engine", "libfuzzer", "hunt_engine")
		pkg := flag.String("package", "hunt_lite", "hunt_lite|hunt_standard|hunt_heavy|hunt_diff")
		lease := flag.Int("engine-lease-sec", 0, "override engine lease (0 = server package default)")
		campaignIDFlag := flag.String("campaign-id", "", "client-stable hunt campaign id")
		idemFlag := flag.String("idempotency-key", "", "Idempotency-Key reused on retry")
		leftTarget := flag.String("left-target", "", "hunt_diff left catalog target_id")
		rightTarget := flag.String("right-target", "", "hunt_diff right catalog target_id")
		family := flag.String("family", "", "hunt_diff family label")
		inputHex := flag.String("input-hex", "", "hunt_diff frozen input hex; required for two-commit orders")
		flag.Parse()
		huntPkg := strings.ToLower(strings.TrimSpace(*pkg))
		if huntPkg == "" {
			huntPkg = "hunt_lite"
		}
		campaignID, idemKey := poolCreateIdentity("hunt", *campaignIDFlag, *idemFlag, *title)
		payload := map[string]any{
			"id":         campaignID,
			"title":      *title,
			"package":    huntPkg,
			"budget_hmc": *budget,
			"status":     "running",
			"owner_ref":  owner,
		}
		if huntPkg == "hunt_diff" {
			payload["family"] = strings.TrimSpace(*family)
			payload["left_target_id"] = strings.TrimSpace(*leftTarget)
			payload["right_target_id"] = strings.TrimSpace(*rightTarget)
			payload["pool_distributed"] = false
			if hx := strings.TrimSpace(*inputHex); hx != "" {
				payload["inputs_hex"] = []string{hx}
			}
		} else {
			payload["catalog"] = true
			payload["target_id"] = strings.TrimSpace(*target)
			payload["pool_distributed"] = true
			payload["hunt_engine"] = strings.TrimSpace(*engine)
			if *shards > 0 {
				payload["budget_shards"] = *shards
			}
			// Do not force a shallow 60s lease — hub package defaults are deeper.
			if *lease > 0 {
				payload["engine_lease_sec"] = *lease
			}
		}
		body, _ := json.Marshal(payload)
		call(hub+"/api/orders/pool/hunt", tok, owner, signer, body, idemKey)
	case "cancel":
		id := flag.String("campaign-id", "", "campaign id")
		flag.Parse()
		if strings.TrimSpace(*id) == "" {
			fatal("need -campaign-id")
		}
		body, _ := json.Marshal(map[string]any{"campaign_id": strings.TrimSpace(*id)})
		call(hub+"/api/orders/pool/cancel", tok, owner, signer, body, "")
	case "prepaid":
		flag.Parse()
		get(hub+"/api/orders/pool/prepaid", tok, owner, signer)
	default:
		fatal("unknown cmd %s", cmd)
	}
}

// ownerProofV2 signs method+path+nonce, the same message as ordersPoolOwnerProofMessageV2.
// The server rejects missing-nonce v1 proofs unless ORDERS_OWNER_PROOF_REQUIRE_V2=0.
func ownerProofV2(signer *nodecrypto.Signer, owner, method, rawURL string) (pub, sig, nonce string, ts int64) {
	owner = chain.OrdersPrepaidNormalizeAddr(owner)
	path := ""
	if u, err := url.Parse(rawURL); err == nil && u != nil {
		path = strings.TrimSpace(u.Path)
	}
	var nb [16]byte
	_, _ = rand.Read(nb[:])
	nonce = hex.EncodeToString(nb[:])
	ts = time.Now().Unix()
	method = strings.ToUpper(strings.TrimSpace(method))
	msg := []byte(fmt.Sprintf("hackme-orders-pool-owner-v2\n%s\n%s\n%s\n%s\n%d",
		owner, method, path, strings.ToLower(nonce), ts))
	return strings.TrimSpace(signer.PublicKeyHex()), strings.TrimSpace(signer.SignHex(msg)), nonce, ts
}

// poolCreateIdentity returns a campaign id and Idempotency-Key that stay the same
// when the same title (or explicit flags/env) is retried. Hub Dig/Hunt reject a
// create that sends neither.
func poolCreateIdentity(kind, campaignID, idemKey, title string) (string, string) {
	id := strings.TrimSpace(campaignID)
	if id == "" {
		id = strings.TrimSpace(os.Getenv("HACKME_ORDERS_CAMPAIGN_ID"))
	}
	if id == "" {
		id = sanitizePoolCreateID(title)
	}
	if id == "" {
		id = kind + "-rc20"
	}
	if kind == "hunt" && !strings.HasPrefix(id, "hunt-") {
		id = "hunt-" + id
	}
	if kind != "hunt" && !strings.HasPrefix(id, "campaign-") {
		id = "campaign-" + id
	}
	if len(id) > 80 {
		id = id[:80]
	}
	key := strings.TrimSpace(idemKey)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("HACKME_ORDERS_IDEMPOTENCY_KEY"))
	}
	if key == "" {
		key = id
	}
	if len(key) < 8 {
		key += "-stable"
	}
	if len(key) > 200 {
		key = key[:200]
	}
	return id, key
}

func sanitizePoolCreateID(title string) string {
	title = strings.ToLower(strings.TrimSpace(title))
	b := make([]byte, 0, len(title))
	lastDash := false
	for i := 0; i < len(title); i++ {
		c := title[i]
		ok := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if ok {
			b = append(b, c)
			lastDash = false
			continue
		}
		if !lastDash && len(b) > 0 {
			b = append(b, '-')
			lastDash = true
		}
	}
	return strings.Trim(string(b), "-")
}

func call(rawURL, tok, owner string, signer *nodecrypto.Signer, body []byte, idemKey string) {
	pub, sig, nonce, ts := ownerProofV2(signer, owner, http.MethodPost, rawURL)
	req, err := http.NewRequest(http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		fatal("%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hackme-Admin-Token", tok)
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Hackme-Orders-Owner-Nonce", nonce)
	if k := strings.TrimSpace(idemKey); k != "" {
		req.Header.Set("Idempotency-Key", k)
	}
	resp, err := netutil.HTTPClientNoRedirect(120 * time.Second).Do(req)
	if err != nil {
		fatal("%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	os.Stdout.Write(raw)
	os.Stdout.Write([]byte("\n"))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		os.Exit(1)
	}
}

func get(rawURL, tok, owner string, signer *nodecrypto.Signer) {
	pub, sig, nonce, ts := ownerProofV2(signer, owner, http.MethodGet, rawURL)
	req, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		fatal("%v", err)
	}
	req.Header.Set("X-Hackme-Admin-Token", tok)
	req.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set("X-Hackme-Orders-Owner-Nonce", nonce)
	resp, err := netutil.HTTPClientNoRedirect(30 * time.Second).Do(req)
	if err != nil {
		fatal("%v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	os.Stdout.Write(raw)
	os.Stdout.Write([]byte("\n"))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		os.Exit(1)
	}
}

func fatal(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}

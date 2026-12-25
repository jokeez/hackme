package main

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"testing"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"
	"hackme/internal/store"

	_ "modernc.org/sqlite"
)

func v2ProofApp(t *testing.T) (*app, string) {
	t.Helper()
	signer, err := nodecrypto.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &app{signer: signer}, chain.OrdersPrepaidNormalizeAddr(signer.Address())
}

// A v2 proof must verify only for the exact method+path it was signed for, so one
// captured proof cannot be presented on another owner-gated endpoint.
func TestOwnerProofV2BindsMethodAndPath(t *testing.T) {
	a, owner := v2ProofApp(t)
	pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(owner, http.MethodPost, "/api/orders/pool/cancel")
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyOrdersPoolOwnerProofV2(owner, http.MethodPost, "/api/orders/pool/cancel", pub, sig, nonce, ts); err != nil {
		t.Fatalf("the proof must verify for its own method+path: %v", err)
	}
	if err := verifyOrdersPoolOwnerProofV2(owner, http.MethodPost, "/api/orders/pool/finalize", pub, sig, nonce, ts); err == nil {
		t.Fatal("a /cancel proof must not verify for /finalize")
	}
	if err := verifyOrdersPoolOwnerProofV2(owner, http.MethodGet, "/api/orders/pool/cancel", pub, sig, nonce, ts); err == nil {
		t.Fatal("a POST proof must not verify for GET")
	}
}

func TestOwnerProofV2NonceSurvivesRestart(t *testing.T) {
	db, err := sql.Open("sqlite", store.SQLiteDSN(filepath.Join(t.TempDir(), "nonce.db")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	const nonce = "0123456789abcdef0123456789abcdef"
	first := &app{db: db}
	if !first.consumeOrdersPoolProofNonce(nonce) {
		t.Fatal("first use must succeed")
	}
	// A new process has an empty memory map. The spent nonce is still in the db.
	restarted := &app{db: db}
	if restarted.consumeOrdersPoolProofNonce(nonce) {
		t.Fatal("a nonce spent before restart must stay spent")
	}
}

func TestOwnerProofV2NonceStoreIsPerDatabase(t *testing.T) {
	open := func() *sql.DB {
		t.Helper()
		db, err := sql.Open("sqlite", store.SQLiteDSN(filepath.Join(t.TempDir(), "nonce.db")))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	const nonce = "0123456789abcdef0123456789abcdef"
	if !(&app{db: open()}).consumeOrdersPoolProofNonce(nonce) {
		t.Fatal("first database must accept the nonce")
	}
	if !(&app{db: open()}).consumeOrdersPoolProofNonce(nonce) {
		t.Fatal("a second database must not treat the nonce as already spent")
	}
}

func TestOwnerProofV2NonceCoversSkewAndInclusiveExpiry(t *testing.T) {
	const nonce = "0123456789abcdef0123456789abcdef"
	const firstUse int64 = 1_800_000_000
	for _, durable := range []bool{false, true} {
		t.Run(strconv.FormatBool(durable), func(t *testing.T) {
			a := &app{}
			var path string
			if durable {
				path = filepath.Join(t.TempDir(), "nonce.db")
				db, err := sql.Open("sqlite", store.SQLiteDSN(path))
				if err != nil {
					t.Fatal(err)
				}
				a.db = db
				t.Cleanup(func() { _ = db.Close() })
			}
			if !a.consumeOrdersPoolProofNonceAt(nonce, firstUse) {
				t.Fatal("first use must succeed")
			}
			if durable {
				// A genuine restart: close the handle and reopen the SQLite file.
				if err := a.db.Close(); err != nil {
					t.Fatal(err)
				}
				db, err := sql.Open("sqlite", store.SQLiteDSN(path))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close() })
				a = &app{db: db}
			}
			for _, elapsed := range []int64{300, 301, 359, 360} {
				if a.consumeOrdersPoolProofNonceAt(nonce, firstUse+elapsed) {
					t.Fatalf("nonce replayed after %ds while a future-skewed proof is still valid", elapsed)
				}
			}
			if !a.consumeOrdersPoolProofNonceAt(nonce, firstUse+361) {
				t.Fatal("expired nonce should be collectible after all proof windows end")
			}
		})
	}
}

func TestOwnerProofV2LegacyNonceMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy-nonce.db")
	db, err := sql.Open("sqlite", store.SQLiteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const firstUse int64 = 1_800_000_000
	const nonce = "0123456789abcdef0123456789abcdef"
	if _, err := db.Exec(`CREATE TABLE orders_owner_proof_nonce (nonce TEXT PRIMARY KEY, expires_at INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO orders_owner_proof_nonce VALUES (?, ?)`, nonce, firstUse+300); err != nil {
		t.Fatal(err)
	}
	// Upgrade after the old expiry, but while the signed proof is still valid.
	if (&app{db: db}).consumeOrdersPoolProofNonceAt(nonce, firstUse+301) {
		t.Fatal("upgrade discarded a still-valid legacy nonce")
	}
	for i := 0; i < 2; i++ {
		if err := ensureOrdersPoolProofNonceSchema(db); err != nil {
			t.Fatal(err)
		}
	}
	var expiry int64
	if err := db.QueryRow(`SELECT expires_at FROM orders_owner_proof_nonce WHERE nonce=?`, nonce).Scan(&expiry); err != nil {
		t.Fatal(err)
	}
	if expiry != firstUse+361 {
		t.Fatalf("migration must extend exactly once: expiry=%d", expiry)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = sql.Open("sqlite", store.SQLiteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	a := &app{db: db}
	if a.consumeOrdersPoolProofNonceAt(nonce, firstUse+360) {
		t.Fatal("reopened legacy nonce accepted at inclusive proof boundary")
	}
	if !a.consumeOrdersPoolProofNonceAt(nonce, firstUse+361) {
		t.Fatal("legacy nonce not collected after its full validity window")
	}
}

func TestOwnerProofV2NonceIsSingleUse(t *testing.T) {
	a, _ := v2ProofApp(t)
	const nonce = "0123456789abcdef0123456789abcdef"
	if !a.consumeOrdersPoolProofNonce(nonce) {
		t.Fatal("first use of a nonce must succeed")
	}
	if a.consumeOrdersPoolProofNonce(nonce) {
		t.Fatal("reusing the same nonce must be rejected")
	}
}

func TestRequireOwnerProofV2GateBlocksCrossEndpointAndReplay(t *testing.T) {
	a, owner := v2ProofApp(t)
	pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(owner, http.MethodPost, "/api/orders/pool/cancel")
	if err != nil {
		t.Fatal(err)
	}
	mk := func(path string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
		r.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
		r.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
		r.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
		r.Header.Set(ordersPoolOwnerNonceHeader, nonce)
		return r
	}
	// Presented on the wrong endpoint: must fail and must NOT consume the nonce.
	if a.requireOrdersPoolOwnerProof(httptest.NewRecorder(), mk("/api/orders/pool/finalize"), owner) {
		t.Fatal("a /cancel proof must not pass on /finalize")
	}
	// Correct endpoint: passes exactly once.
	if !a.requireOrdersPoolOwnerProof(httptest.NewRecorder(), mk("/api/orders/pool/cancel"), owner) {
		t.Fatal("the proof must pass on its bound endpoint")
	}
	// Replay on the correct endpoint: nonce already used.
	if a.requireOrdersPoolOwnerProof(httptest.NewRecorder(), mk("/api/orders/pool/cancel"), owner) {
		t.Fatal("a replayed proof must be rejected")
	}
}

func attachAppOwnerProofV2(t *testing.T, a *app, req *http.Request, owner string) {
	t.Helper()
	pub, sig, nonce, ts, err := a.signOrdersPoolOwnerProofV2(owner, req.Method, req.URL.Path)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
	req.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
	req.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
	req.Header.Set(ordersPoolOwnerNonceHeader, nonce)
}

func TestRequireOwnerProofV2FlagRejectsLegacyV1(t *testing.T) {
	a, owner := v2ProofApp(t)
	pub, sig, ts, err := a.signOrdersPoolOwnerProof(owner) // legacy v1, no nonce
	if err != nil {
		t.Fatal(err)
	}
	mk := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/api/orders/pool/cancel", nil)
		r.Header.Set("X-Hackme-Orders-Owner-Ref", owner)
		r.Header.Set("X-Hackme-Orders-Owner-PubKey", pub)
		r.Header.Set("X-Hackme-Orders-Owner-Sig", sig)
		r.Header.Set("X-Hackme-Orders-Owner-Ts", strconv.FormatInt(ts, 10))
		return r
	}
	if a.requireOrdersPoolOwnerProof(httptest.NewRecorder(), mk(), owner) {
		t.Fatal("v1 must be rejected by default")
	}
	t.Setenv("ORDERS_OWNER_PROOF_REQUIRE_V2", "0")
	if !a.requireOrdersPoolOwnerProof(httptest.NewRecorder(), mk(), owner) {
		t.Fatal("v1 must be accepted only when require-v2 is explicitly off")
	}
	t.Setenv("ORDERS_OWNER_PROOF_REQUIRE_V2", "1")
	if a.requireOrdersPoolOwnerProof(httptest.NewRecorder(), mk(), owner) {
		t.Fatal("v1 must be rejected when require-v2 is on")
	}
}

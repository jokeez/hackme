//go:build longe2e

// Command long_address_local_e2e drives real HackMe node, coordinator and (optionally)
// exchange-api binaries through the long-address gate on a throwaway chain.
//
// Run it through scripts/tests/long_address_local_e2e.sh. Every key and token is
// generated per run, every listener is loopback, and child processes get a
// scrubbed environment. Escrow v2 heights stay unset.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"hackme/internal/chain"
	"hackme/internal/nodecrypto"

	_ "modernc.org/sqlite"
)

type M = map[string]any

const unit = uint64(100_000_000)

type step struct {
	ID       string `json:"id"`
	Status   string `json:"status"`
	Evidence string `json:"evidence"`
}

type key struct {
	dir  string
	s    *nodecrypto.Signer
	seed string
}

func (k key) short() string { return k.s.Address() }
func (k key) long() string  { return k.s.LongAddress() }
func (k key) form(f string) string {
	if f == "long" {
		return k.long()
	}
	return k.short()
}

type proc struct {
	cmd  *exec.Cmd
	done chan struct{}
}

type env struct {
	bin, work, repo, spa string
	port                 int
	hub, coord, api      string
	admin, pub, secret   string
	coordAdmin, exAdmin  string
	chainID              string
	hubKey, faucet       key
	keys                 map[string]key
	hotAddr, hotSeed     string
	procs                []*proc
	steps                []step
	db                   *sql.DB
	fuzzDB               string
	stamp                string
}

func main() {
	e := &env{stamp: strconv.FormatInt(time.Now().Unix(), 36)}
	flag.StringVar(&e.bin, "bin", "", "directory with hackme, hackme-wallet, coordinator, [exchange-api, compat-audit]")
	flag.StringVar(&e.work, "work", "", "empty work directory")
	flag.StringVar(&e.repo, "repo", ".", "hackme checkout")
	flag.StringVar(&e.spa, "spa", "", "optional hackme-exchange checkout")
	flag.IntVar(&e.port, "port", 28640, "first of five loopback ports")
	out := flag.String("out", "", "report path")
	only := flag.String("only", "", "comma list of orders,wallet,exchange (default all)")
	suites := flag.String("suites", "", "prerequisite suite results, name=PASS|FAIL,...")
	flag.Parse()
	if e.bin == "" || e.work == "" || e.port < 1024 || (e.port <= 8080 && e.port+4 >= 8080) {
		fmt.Fprintln(os.Stderr, "need -bin, -work and a port range away from 8080")
		os.Exit(2)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	for _, i := range ifaces {
		if i.Flags&net.FlagLoopback == 0 {
			fmt.Fprintln(os.Stderr, "refusing to run outside a private network namespace")
			os.Exit(2)
		}
	}
	e.repo, _ = filepath.Abs(e.repo)
	for _, s := range strings.Split(*suites, ",") {
		if name, st, found := strings.Cut(s, "="); found {
			if st != "PASS" {
				st = "FAIL"
			}
			e.steps = append(e.steps, step{"suite." + name, st, "suite-" + name + ".log"})
		}
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go func() { <-sig; e.stopAll(); os.Exit(130) }()

	ok := e.section("setup", e.setup)
	if ok {
		run := func(n string) bool { return *only == "" || strings.Contains(*only, n) }
		if run("orders") {
			for _, f := range []string{"long", "short"} {
				e.section("orders."+f, func() { e.prepaidCircle(f) })
			}
		}
		if run("wallet") {
			e.section("wallet", e.walletOrders)
		}
		if run("exchange") {
			if _, err := os.Stat(filepath.Join(e.bin, "exchange-api")); err == nil {
				e.section("exchange", e.exchange)
			} else {
				e.skip("exchange", "no exchange-api checkout given")
			}
		}
	}
	e.stopAll()
	failed := 0
	for _, s := range e.steps {
		if s.Status == "FAIL" {
			failed++
		}
	}
	if *out != "" {
		raw, _ := json.MarshalIndent(M{"ok": failed == 0, "gate_complete": false, "steps": e.steps}, "", "  ")
		_ = os.WriteFile(*out, append(raw, '\n'), 0o644)
	}
	fmt.Printf("%d steps, %d failed\n", len(e.steps), failed)
	if failed > 0 {
		os.Exit(1)
	}
}

type failure struct{ id, msg string }

var current string

func at(id string) { current = id }

func check(c bool, f string, a ...any) {
	if !c {
		panic(failure{current, fmt.Sprintf(f, a...)})
	}
}
func must(err error) {
	if err != nil {
		check(false, "%v", err)
	}
}

func (e *env) record(id, st, ev string) {
	ev = scrub(ev)
	e.steps = append(e.steps, step{id, st, ev})
	fmt.Printf("%-12s %-44s %s\n", st, id, ev)
}
func (e *env) pass(f string, a ...any) { e.record(current, "PASS", fmt.Sprintf(f, a...)) }
func (e *env) skip(id, why string)     { e.record(id, "NOT_COVERED", why) }

var secretRE = regexp.MustCompile(`"(csrf_token|secret_base32|otpauth_url|orders_owner_secret|customer_report_token|report_token|token|recovery_codes)"\s*:\s*("[^"]*"|\[[^\]]*\])`)

func scrub(s string) string {
	s = secretRE.ReplaceAllString(s, `"$1":"<redacted>"`)
	if len(s) > 900 {
		s = s[:900] + "…"
	}
	return s
}

func (e *env) section(id string, fn func()) (ok bool) {
	at(id)
	defer func() {
		if r := recover(); r != nil {
			if f, isF := r.(failure); isF {
				e.record(f.id, "FAIL", f.msg)
				return
			}
			e.record(current, "FAIL", fmt.Sprint(r))
		}
	}()
	fn()
	return true
}

func rnd(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (e *env) newKey(name string) key {
	dir := filepath.Join(e.work, "keys", name)
	must(os.MkdirAll(dir, 0o700))
	seed := rnd(32)
	must(os.WriteFile(filepath.Join(dir, "node_ed25519.seed"), []byte(seed), 0o600))
	s, err := nodecrypto.Load(dir)
	must(err)
	return key{dir, s, seed}
}

// near keeps the legacy 16-hex prefix and changes the last character.
func near(long string) string {
	c := "0"
	if strings.HasSuffix(long, "0") {
		c = "1"
	}
	return long[:len(long)-1] + c
}

func (e *env) addr(i int) string { return "127.0.0.1:" + strconv.Itoa(e.port+i) }

func (e *env) start(name, bin string, vars map[string]string) *proc {
	dir := filepath.Join(e.work, "run-"+name)
	must(os.MkdirAll(dir, 0o700))
	exe := filepath.Join(dir, filepath.Base(bin))
	if _, err := os.Stat(exe); err != nil {
		src := filepath.Join(e.bin, bin)
		if os.Link(src, exe) != nil {
			raw, err := os.ReadFile(src)
			must(err)
			must(os.WriteFile(exe, raw, 0o700))
		}
	}
	cmd := exec.Command(exe)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + e.work, "WORKER_ID=la-e2e-" + e.stamp + "-" + name,
		"HACKME_WORKER_LOCK_DIR=" + filepath.Join(dir, "locks")}
	for k, v := range vars {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	logf, err := os.OpenFile(filepath.Join(e.work, name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	must(err)
	cmd.Stdout, cmd.Stderr = logf, logf
	must(cmd.Start())
	p := &proc{cmd, make(chan struct{})}
	go func() { _ = cmd.Wait(); logf.Close(); close(p.done) }()
	e.procs = append(e.procs, p)
	return p
}

func (p *proc) stop() {
	select {
	case <-p.done:
		return
	default:
	}
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(8 * time.Second):
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		<-p.done
	}
}

func (e *env) stopAll() {
	for i := len(e.procs) - 1; i >= 0; i-- {
		e.procs[i].stop()
	}
}

type client struct {
	base string
	c    *http.Client
	h    map[string]string
}

func newClient(base string, h map[string]string) *client {
	jar, _ := cookiejar.New(nil)
	if h == nil {
		h = map[string]string{}
	}
	return &client{base, &http.Client{Jar: jar, Timeout: 330 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, h}
}

func (c *client) try(method, path string, body any, extra map[string]string) (int, M, error) {
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, _ := json.Marshal(b)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range c.h {
		req.Header.Set(k, v)
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	res, err := c.c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	m := M{}
	if json.Unmarshal(raw, &m) != nil {
		m = M{"raw": strings.TrimSpace(string(raw))}
	}
	return res.StatusCode, m, nil
}

func (c *client) do(method, path string, body any, extra ...map[string]string) (int, M) {
	var x map[string]string
	if len(extra) > 0 {
		x = extra[0]
	}
	for i := 0; ; i++ {
		code, m, err := c.try(method, path, body, x)
		must(err)
		if code == 429 && i < 20 && x == nil {
			time.Sleep(2 * time.Second)
			continue
		}
		return code, m
	}
}

func (c *client) ok(method, path string, body any) M {
	code, m := c.do(method, path, body)
	check(code == 200, "%s %s -> %d %s", method, path, code, js(m))
	return m
}

func js(v any) string { b, _ := json.Marshal(v); return string(b) }
func str(m M, k string) string {
	s, _ := m[k].(string)
	return s
}
func num(m M, k string) float64 { f, _ := m[k].(float64); return f }
func obj(m M, k string) M {
	o, _ := m[k].(map[string]any)
	if o == nil {
		return M{}
	}
	return o
}
func list(m M, k string) []M {
	var out []M
	l, _ := m[k].([]any)
	for _, v := range l {
		if o, ok := v.(map[string]any); ok {
			out = append(out, o)
		}
	}
	return out
}

func wait(what string, d time.Duration, fn func() (bool, string)) {
	end := time.Now().Add(d)
	for {
		ok, last := fn()
		if ok {
			return
		}
		if time.Now().After(end) {
			check(false, "timeout waiting for %s: %s", what, last)
		}
		time.Sleep(time.Second)
	}
}

func (e *env) ready(p *proc, url string) {
	c := newClient(url, nil)
	wait(url, 60*time.Second, func() (bool, string) {
		select {
		case <-p.done:
			check(false, "process for %s exited; see logs in %s", url, e.work)
		default:
		}
		code, _, err := c.try("GET", "", nil, nil)
		return err == nil && code == 200, fmt.Sprint(code, err)
	})
}

func (e *env) nodeEnv(k key) map[string]string {
	return map[string]string{
		"HACKME_ADMIN_TOKEN":                     e.admin,
		"HACKME_DATA_DIR":                        k.dir,
		"HACKME_REPO_ROOT":                       e.repo,
		"HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT":  "2",
		"HACKME_ECONOMICS_V2_ACTIVATION_CONFIRM": "2",
		"HACKME_ECONOMICS_V2_MIN_LEAD_BLOCKS":    "0",
		"HACKME_CHAIN_AUTHORITY_PUBKEY":          e.hubKey.s.PublicKeyHex(),
		"HACKME_V2_CHAIN_ID":                     "hackme-local-e2e",
		"HACKME_GPU_DISABLE":                     "1",
		"HACKME_RIG_PROFILE_AUTO":                "0",
		"HACKME_UPDATE_CHECK_DISABLE":            "1",
		"HACKME_FUZZ_AUTORUN":                    "0",
		"HACKME_HUNT_LOCAL_AUTORUN":              "0",
		"HACKME_FROM_CODE":                       "0",
		"HACKME_MINER_CPU_WORKERS":               "4",
	}
}

func (e *env) hubC() *client {
	return newClient(e.hub, map[string]string{"X-Hackme-Admin-Token": e.admin})
}

func (e *env) q(db *sql.DB, query string, args ...any) string {
	var s sql.NullString
	err := db.QueryRow(query, args...).Scan(&s)
	if err != sql.ErrNoRows {
		must(err)
	}
	return s.String
}

func openDB(path string) *sql.DB {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(10000)")
	must(err)
	return db
}

func (e *env) setup() {
	e.hub, e.coord, e.api = "http://"+e.addr(0), "http://"+e.addr(1), "http://"+e.addr(2)
	e.admin, e.pub, e.secret, e.coordAdmin, e.exAdmin = rnd(24), rnd(24), rnd(24), rnd(24), rnd(24)
	e.hubKey, e.faucet = e.newKey("hub"), e.newKey("faucet")
	e.fuzzDB = filepath.Join(e.work, "coordinator_fuzz.db")
	cp := e.start("coordinator", "coordinator", map[string]string{
		"HACKME_COORDINATOR_ADDR":                 e.addr(1),
		"HACKME_COORDINATOR_DB":                   filepath.Join(e.work, "coordinator.db"),
		"HACKME_COORDINATOR_FUZZ_DB":              e.fuzzDB,
		"HACKME_COORDINATOR_ADMIN_TOKEN":          e.coordAdmin,
		"HACKME_COORDINATOR_WORKER_TOKEN":         rnd(24),
		"HACKME_COORDINATOR_ORDERS_PUBLISH_TOKEN": e.pub,
		"HACKME_COORDINATOR_ORDERS_ADMIN_TOKEN":   e.admin,
		"HACKME_ORDERS_PREPAID_HUB_SECRET":        e.secret,
		"HACKME_CHAIN_MINTING_HUB":                "1",
		"HACKME_COORDINATOR_ORDERS_URL":           e.hub,
		"HACKME_COORDINATOR_REQUIRE_ADMIN_TOKEN":  "1",
		"HACKME_ECONOMICS_V2_ACTIVATION_HEIGHT":   "2",
	})
	e.ready(cp, e.coord+"/health")

	v := e.nodeEnv(e.hubKey)
	for k, val := range map[string]string{
		"HACKME_BIND_ADDR": e.addr(0), "HACKME_CHAIN_MINTING_HUB": "1", "HACKME_CHAIN_LEADER_LOCAL_POH": "1",
		"HACKME_ORDERS_PUBLISH_TOKEN": e.pub, "HACKME_POOL_ORDERS_PUBLISH_TOKEN": e.pub,
		"HACKME_ORDERS_PREPAID_HUB_SECRET": e.secret, "HACKME_ORDERS_OWNER_SECRET_DIR": filepath.Join(e.work, "owner-secrets"),
		"HACKME_POOL_COORDINATOR_URL": e.coord, "HACKME_COORDINATOR_URL": e.coord,
		"HACKME_COORDINATOR_ADMIN_TOKEN": e.coordAdmin, "HACKME_POOL_SYNC_PREFER_LOOPBACK": "0",
	} {
		v[k] = val
	}
	p := e.start("hub", "hackme", v)
	e.ready(p, e.hub+"/api/status")
	e.hubC().ok("POST", "/api/genesis", nil)
	p.stop()

	// One-time fixture: move part of the genesis supply to throwaway keys while
	// the hub is stopped. Everything after this is a signed transfer.
	e.db = openDB(filepath.Join(e.hubKey.dir, "hackme.db"))
	e.hotSeed = rnd(32)
	raw, _ := hex.DecodeString(e.hotSeed)
	derived := sha256.Sum256(append([]byte("hackme-exchange-native-hot-hmc-sup-v1"), raw...))
	e.hotAddr = nodecrypto.AddressForPublicKey(ed25519.NewKeyFromSeed(derived[:]).Public().(ed25519.PublicKey))
	seed := map[string]uint64{e.hubKey.short(): 2000 * unit, e.faucet.short(): 2000 * unit, e.hotAddr: 2000 * unit}
	e.keys = map[string]key{}
	for _, f := range []string{"long", "short"} {
		for name, amt := range map[string]uint64{"orders": 20, "wallet": 40, "ex": 50} {
			k := e.newKey(name + "-" + f)
			e.keys[name+"-"+f] = k
			if name != "orders" { // orders accounts are funded by a real transfer
				seed[k.form(f)] = amt * unit
			}
		}
	}
	for a, u := range seed {
		_, err := e.db.Exec(`UPDATE accounts SET balance_units=balance_units-? WHERE address=?`, u, chain.DevFeeAddress)
		must(err)
		_, err = e.db.Exec(`INSERT INTO accounts(address,balance_units) VALUES(?,?) ON CONFLICT(address) DO UPDATE SET balance_units=excluded.balance_units`, a, u)
		must(err)
	}
	// Keep the throwaway chain's difficulty low so blocks arrive in seconds.
	_, err := e.db.Exec(`CREATE TRIGGER la_e2e_fast AFTER UPDATE ON meta WHEN NEW.key='poh_target_mod' AND CAST(NEW.value AS INTEGER)>20000000
		BEGIN UPDATE meta SET value='20000000' WHERE key='poh_target_mod'; END`)
	must(err)
	_, err = e.db.Exec(`UPDATE wallet SET balance_hmc=2000, balance_units=? WHERE id=1`, 2000*unit)
	must(err)

	v["HACKME_AUTO_START_MINING"] = "1"
	p = e.start("hub", "hackme", v)
	e.ready(p, e.hub+"/api/status")
	c := e.hubC()
	if m := c.ok("GET", "/api/status?lite=1", nil); m["mining"] != true {
		c.do("POST", "/api/mining/start", nil)
	}
	var st M
	wait("economics v2 tip", 180*time.Second, func() (bool, string) {
		st = c.ok("GET", "/api/status?lite=1", nil)
		return num(st, "tip_height") >= 9, fmt.Sprint(st["tip_height"])
	})
	e.chainID = str(st, "tx_chain_id")
	check(e.chainID == "hackme-local-e2e" && obj(st, "economics_v2")["active_at_tip"] == true, "v2 inactive: %s", js(st["economics_v2"]))
	e.pass("hub+coordinator up, tip=%.0f tx_chain_id=%s", num(st, "tip_height"), e.chainID)
}

func (e *env) bal(a string) uint64 {
	return uint64(num(e.hubC().ok("GET", "/api/address/"+a, nil), "balance_units"))
}

func (e *env) submit(k key, from, to string, units uint64, memo string) (int, M) {
	c := e.hubC()
	tx := chain.TransferTx{TxType: "transfer_v1", From: from, To: to, AmountUnits: units, FeeUnits: chain.DefaultTransferMinFee,
		Nonce: uint64(num(c.ok("GET", "/api/address/"+from, nil), "next_nonce")), TimestampUnix: time.Now().Unix(),
		Memo: memo, PubKeyEd25519: k.s.PublicKeyHex(), ChainID: e.chainID}
	canon, err := tx.CanonicalBytes()
	must(err)
	tx.SigEd25519 = k.s.SignHex(canon)
	return c.do("POST", "/api/tx/send", tx)
}

func (e *env) included(h string) M {
	var m M
	wait("tx "+h, 240*time.Second, func() (bool, string) {
		_, m = e.hubC().do("GET", "/api/tx/"+h, nil)
		s := str(m, "status")
		check(s != "rejected" && s != "failed", "tx %s: %s", h, js(m))
		return s == "included" || s == "applied" || s == "confirmed", js(m)
	})
	return m
}

func (e *env) send(k key, from, to string, units uint64, memo string) string {
	code, m := e.submit(k, from, to, units, memo)
	h := str(m, "tx_hash")
	check(code/100 == 2 && h != "", "send %s->%s: %d %s", from, to, code, js(m))
	e.included(h)
	return h
}

func (e *env) txFrom(h string) string {
	return e.q(e.db, `SELECT from_address FROM tx_history WHERE tx_hash=?`, h)
}
func (e *env) txTo(h string) string {
	return e.q(e.db, `SELECT to_address FROM tx_history WHERE tx_hash=?`, h)
}

func hmc(u uint64) string { return strconv.FormatFloat(float64(u)/1e8, 'f', -1, 64) }

func (e *env) pool(k key, owner, method, path string, body any) (int, M) {
	c := newClient(e.hub, map[string]string{"X-Hackme-Admin-Token": e.pub})
	full := "/api/orders/pool/" + path
	for i := 0; ; i++ {
		nonce, ts := rnd(16), time.Now().Unix()
		msg := fmt.Sprintf("hackme-orders-pool-owner-v2\n%s\n%s\n%s\n%s\n%d", chain.OrdersPrepaidNormalizeAddr(owner), method, full, nonce, ts)
		code, m := c.do(method, full, body, map[string]string{
			"X-Hackme-Orders-Owner-Ref": owner, "X-Hackme-Orders-Owner-PubKey": k.s.PublicKeyHex(),
			"X-Hackme-Orders-Owner-Sig": k.s.SignHex([]byte(msg)), "X-Hackme-Orders-Owner-Ts": strconv.FormatInt(ts, 10),
			"X-Hackme-Orders-Owner-Nonce": nonce, "Idempotency-Key": "la-e2e-" + rnd(8)})
		if code == 429 && i < 20 {
			time.Sleep(2 * time.Second)
			continue
		}
		return code, m
	}
}

func (e *env) poolOK(k key, owner, method, path string, body any) M {
	code, m := e.pool(k, owner, method, path, body)
	check(code == 200, "%s %s -> %d %s", method, path, code, js(m))
	return m
}

func (e *env) prepaid(k key, owner string) float64 {
	m := e.poolOK(k, owner, "GET", "prepaid", nil)
	check(str(m, "owner_ref") == k.short(), "prepaid owner_ref: %s", js(m))
	return num(m, "spendable_hmc")
}

func other(f string) string {
	if f == "long" {
		return "short"
	}
	return "long"
}

func (e *env) prepaidCircle(f string) {
	id := func(s string) { at("orders." + f + "." + s) }
	k := e.keys["orders-"+f]
	me, sib := k.form(f), k.form(other(f))

	id("fund")
	e.send(e.faucet, e.faucet.short(), me, 20*unit, "la-e2e topup")
	check(e.bal(me) == 20*unit && e.bal(sib) == 0, "topup leaked across forms")
	tx := e.send(k, me, chain.DevFeeAddress, 15*unit, chain.OrdersFundMemo(me))
	check(e.txFrom(tx) == me, "funding debited %s", e.txFrom(tx))
	left := e.bal(me)
	if f == "long" {
		id("fund.prefix-only")
		code, m := e.pool(k, near(me), "POST", "fund/confirm", M{"tx_hash": tx, "amount_units": 15 * unit})
		check(code == 401, "prefix-only confirm -> %d %s", code, js(m))
		code2, m2 := e.submit(k, near(me), sib, unit, "forged")
		check(code2 == 400 && str(m2, "code") == "address_pubkey_mismatch", "prefix-only spend -> %d %s", code2, js(m2))
		e.pass("confirm 401 %s; chain spend %d %s", str(m, "code"), code2, str(m2, "code"))
		id("fund")
	}
	e.poolOK(k, me, "POST", "fund/confirm", M{"tx_hash": tx, "amount_units": 15 * unit})
	e.pass("tx %.12s from %s account, confirmed with %s Owner-Ref", tx, f, f)

	id("owner-proof")
	before := e.prepaid(k, me)
	stranger := e.newKey("stranger-" + f)
	code, m := e.pool(stranger, me, "GET", "prepaid", nil)
	check(code == 401 || code == 403, "foreign key proof -> %d %s", code, js(m))
	if f == "long" {
		code, m = e.pool(k, near(me), "GET", "prepaid", nil)
		check(code == 401, "prefix-only proof -> %d %s", code, js(m))
	}
	if f == "long" {
		e.pass("v2 proof accepted; foreign key and prefix-only ref refused (%d)", code)
	} else {
		e.pass("v2 proof accepted; foreign key refused (%d)", code)
	}

	id("prepaid")
	check(before >= 14.99, "prepaid %.4f", before)
	check(e.prepaid(k, sib) == before, "prepaid differs by form")
	check(e.q(e.db, `SELECT group_concat(address) FROM orders_prepaid WHERE address LIKE ?`, k.short()+"%") == k.short(), "prepaid rows not single legacy key")
	e.pass("%.4f HMC under one legacy prepaid key, same via both forms", before)

	id("admission")
	cid := "campaign-la-" + f + "-" + e.stamp
	dig := M{"title": "la-e2e-" + f, "campaign_id": cid, "dig_package": "scan", "dig_preset": "scan_smoke", "budget_hmc": 1.0,
		"budget_runs": 64, "pool_distributed": true, "create_poh_order": false, "payer_ref": me, "depth_tier": "wasm_only"}
	if f == "long" {
		code, m = e.pool(k, near(me), "POST", "dig", dig)
		check(code == 401, "prefix-only dig -> %d %s", code, js(m))
	}
	m = e.poolOK(k, me, "POST", "dig", dig)
	if s := str(m, "campaign_id"); s != "" {
		cid = s
	}
	cdb := openDB(e.fuzzDB)
	defer cdb.Close()
	var co string
	wait("coordinator campaign", 30*time.Second, func() (bool, string) {
		co = e.q(cdb, `SELECT owner_ref FROM fuzz_campaigns WHERE id=?`, cid)
		return co != "", js(m)
	})
	ho := e.q(e.db, `SELECT owner_ref FROM fuzz_campaigns WHERE id=?`, cid)
	esc := e.q(e.db, `SELECT payer_address||'|'||debit_address FROM fuzz_campaign_escrow WHERE campaign_id=?`, cid)
	check(ho == k.short() && co == k.short(), "owner hub=%s coord=%s", ho, co)
	check(esc == k.short()+"|"+chain.DevFeeAddress, "escrow payer|debit=%s", esc)
	mid := e.prepaid(k, me)
	check(before-mid > 0.9999 && before-mid < 1.0001, "prepaid debit %.4f", before-mid)
	e.pass("%s on hub+coordinator; owner=payer=legacy key, debit=treasury; prepaid %.4f", cid, mid)

	id("cancel")
	if f == "long" {
		code, m = e.pool(k, near(me), "POST", "cancel", M{"campaign_id": cid})
		check(code == 401, "prefix-only cancel -> %d %s", code, js(m))
	}
	wait("cancel", 120*time.Second, func() (bool, string) {
		code, m = e.pool(k, me, "POST", "cancel", M{"campaign_id": cid})
		check(code == 200 || str(m, "code") == "escrow_close_pending", "cancel -> %d %s", code, js(m))
		return e.q(e.db, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, cid) == "closed", js(m)
	})
	e.pass("escrow closed")

	id("refund")
	after := e.prepaid(k, me)
	check(after-before > -0.1001 && after-before < -0.0999, "refund: before %.4f mid %.4f after %.4f", before, mid, after)
	check(e.prepaid(k, sib) == after, "prepaid diverged")
	check(e.bal(me) == left && e.bal(sib) == 0, "chain balances moved during prepaid cycle")
	e.pass("prepaid %.4f (0.9 refunded, 0.1 v2 order fee kept); chain %s=%s, %s=0", after, f, hmc(left), other(f))
}

func (e *env) wallet(name string, k key) (*proc, *client) {
	v := e.nodeEnv(k)
	base := "http://" + e.addr(3)
	for kk, val := range map[string]string{"HACKME_BIND_ADDR": e.addr(3), "HACKME_DESKTOP_MODE": "1", "DESKTOP_PROFILE": "orders",
		"HACKME_SKIP_ORPHAN_REAP": "1", "HACKME_CANONICAL_CHAIN_URL": e.hub, "HACKME_CANONICAL_RELAY_ADMIN_TOKEN": e.admin,
		"HACKME_WALLET_CANON_CACHE_SEC": "1", "HACKME_ADDRESS_AUTOBIND": "0"} {
		v[kk] = val
	}
	p := e.start(name, "hackme-wallet", v)
	e.ready(p, base+"/api/status")
	return p, newClient(base, map[string]string{"X-Hackme-Admin-Token": e.admin, "Origin": base, "Referer": base + "/", "Sec-Fetch-Site": "same-origin"})
}

func (e *env) claim(k key, owner, cid, tx string, order []byte) (int, M) {
	ts := time.Now().Unix()
	h := sha256.Sum256(order)
	msg := "hackme-orders-pool-escrow|v1|" + cid + "|" + tx + "|" + owner + "|" + strconv.FormatInt(ts, 10) + "|" + hex.EncodeToString(h[:])
	return newClient(e.hub, nil).do("POST", "/api/orders/pool-escrow", M{"campaign_id": cid, "owner_address": owner,
		"owner_pubkey_ed25519": k.s.PublicKeyHex(), "funding_tx_hash": tx, "timestamp_unix": ts,
		"sig_ed25519": k.s.SignHex([]byte(msg)), "order": json.RawMessage(order)})
}

func (e *env) walletOrders() {
	type pending struct {
		f, cid, me, sib string
		left            uint64
	}
	var todo []pending
	order := M{"dig_preset": "scan_smoke", "dig_package": "scan", "title": "la-e2e"}
	for _, f := range []string{"long", "short"} {
		e.section("wallet."+f, func() {
			id := func(s string) { at("wallet." + f + "." + s) }
			k := e.keys["wallet-"+f]
			me, sib := k.form(f), k.form(other(f))
			p, w := e.wallet("wallet-"+f, k)
			defer p.stop()

			id("fund-orders")
			m := w.ok("POST", "/api/orders/fund", M{"amount_hmc": 15})
			tx := str(m, "tx_hash")
			check(tx != "", "fund: %s", js(m))
			e.included(tx)
			if m["ok"] != true {
				m = w.ok("POST", "/api/orders/fund/confirm", M{"tx_hash": tx, "amount_hmc": 15})
			}
			check(e.txFrom(tx) == me, "Fund Orders debited %s", e.txFrom(tx))
			sp := num(w.ok("GET", "/api/wallet", nil), "balance_orders_spendable_hmc")
			check(sp >= 14.99, "spendable %.4f %s", sp, js(m))
			e.pass("POST /api/orders/fund debited %s account; local spendable %.4f", f, sp)

			id("pool-order")
			m = w.ok("POST", "/api/orders/pool-order", order)
			cid, ftx := str(m, "campaign_id"), str(m, "funding_tx_hash")
			check(cid != "" && ftx != "", "pool order: %s", js(m))
			check(e.txFrom(ftx) == me && e.txTo(ftx) == e.hubKey.long(), "paid %s -> %s", e.txFrom(ftx), e.txTo(ftx))
			owner := e.q(e.db, `SELECT owner FROM orders_pool_escrow WHERE campaign_id=?`, cid)
			ldb := openDB(filepath.Join(k.dir, "hackme.db"))
			local := e.q(ldb, `SELECT owner_ref FROM fuzz_campaigns WHERE id=?`, cid)
			ldb.Close()
			check(owner == me && local == k.short(), "hub owner=%s local owner=%s", owner, local)
			cdb := openDB(e.fuzzDB)
			co := e.q(cdb, `SELECT owner_ref FROM fuzz_campaigns WHERE id=?`, cid)
			cdb.Close()
			check(co == me || co == k.short(), "coordinator owner %q", co)
			e.pass("%s paid from %s to hub long; hub owner=concrete debit, local owner=legacy, coord owner len=%d", cid, f, len(co))

			if f == "long" {
				id("pool-order.negative")
				raw, _ := json.Marshal(order)
				code, r := e.claim(k, near(me), cid, ftx, raw)
				check(code == 401, "prefix-only claim -> %d %s", code, js(r))
				// An unbound payment from the long account cannot be claimed as the short one.
				cid2 := "campaign-la-sib-" + e.stamp
				ftx2 := e.send(k, me, e.hubKey.long(), unit, "orders_escrow:v1:"+cid2)
				code2, r2 := e.claim(k, sib, cid2, ftx2, raw)
				check(code2 == 400 && str(r2, "code") == "funding_wrong_sender", "sibling claim -> %d %s", code2, js(r2))
				e.pass("prefix-only claim 401 %s; short sibling claim %d %s", str(r, "code"), code2, str(r2, "code"))
			}

			id("pool-order.cancel")
			left := e.bal(me)
			e.hubC().ok("POST", "/api/fuzz/campaigns/"+cid+"/status", M{"status": "cancelled"})
			wait("escrow close", 120*time.Second, func() (bool, string) {
				s := e.q(e.db, `SELECT status FROM fuzz_campaign_escrow WHERE campaign_id=?`, cid)
				return s == "closed", s
			})
			e.pass("hub-side cancel closed escrow")
			todo = append(todo, pending{f, cid, me, sib, left})
		})
	}
	for _, t := range todo {
		e.section("wallet."+t.f+".pool-order.refund", func() {
			var got uint64
			wait("on-chain refund", 240*time.Second, func() (bool, string) {
				got = e.bal(t.me)
				return got > t.left, e.q(e.db, `SELECT refund_status||' '||refund_error FROM orders_pool_escrow WHERE campaign_id=?`, t.cid)
			})
			check(got-t.left == 9*unit/10, "refunded %s", hmc(got-t.left))
			check(e.bal(t.sib) == 0, "refund reached sibling account")
			from := e.q(e.db, `SELECT from_address FROM tx_history WHERE to_address=? AND tx_json LIKE '%orders_escrow_refund%'`, t.me)
			check(from == e.hubKey.long() || from == e.hubKey.short(), "refund sender %q", from)
			e.pass("%s HMC refunded on chain to the exact %s debit account (hub sender len=%d); sibling 0", hmc(got-t.left), t.f, len(from))
		})
	}
}

// ---- exchange ----

func (e *env) exAdminC() *client {
	return newClient(e.api, map[string]string{"X-Admin-Token": e.exAdmin})
}

func (e *env) login(k key, addr string) (int, M, *client) {
	c := newClient(e.api, nil)
	ch := c.ok("POST", "/auth/challenge", M{"address": addr})
	check(strings.Contains(str(ch, "message"), "|"+addr+"|"), "challenge omits presented form: %s", js(ch))
	code, m := c.do("POST", "/auth/verify", M{"challenge_id": str(ch, "challenge_id"), "address": addr,
		"pubkey_ed25519": k.s.PublicKeyHex(), "sig_ed25519": k.s.SignHex([]byte(str(ch, "message")))})
	c.h["X-CSRF-Token"] = str(m, "csrf_token")
	return code, m, c
}

func (e *env) loginOK(k key, addr string) *client {
	code, m, c := e.login(k, addr)
	check(code == 200 && str(m, "address") == k.short(), "login %s -> %d %s", addr, code, js(m))
	return c
}

func exBal(c *client) (amount, reserved uint64) {
	for _, b := range list(c.ok("GET", "/balances", nil), "balances") {
		if str(b, "asset") == "HMC" {
			return uint64(num(b, "amount")), uint64(num(b, "reserved"))
		}
	}
	return 0, 0
}

func totp(secret string, stepN int64) string {
	raw, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(strings.TrimRight(strings.ToUpper(secret), "="))
	must(err)
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(stepN))
	h := hmac.New(sha1.New, raw)
	h.Write(b[:])
	s := h.Sum(nil)
	o := s[len(s)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(s[o:])&0x7fffffff)%1000000)
}

func (e *env) exchange() {
	dir := filepath.Join(e.work, "exchange")
	must(os.MkdirAll(dir, 0o700))
	dbp := filepath.Join(dir, "exchange.db")
	p := e.start("exchange", "exchange-api", map[string]string{
		"EXCHANGE_BIND_HOST": "127.0.0.1", "EXCHANGE_BIND_PORT": strconv.Itoa(e.port + 2),
		"EXCHANGE_DATA_DIR": dir, "EXCHANGE_DB_PATH": dbp, "EXCHANGE_DB_DRIVER": "sqlite",
		"EXCHANGE_JWT_SECRET": rnd(32), "EXCHANGE_ADMIN_TOKEN": e.exAdmin, "EXCHANGE_TOTP_SEAL_KEY": rnd(32),
		"EXCHANGE_LAB_ENDPOINTS": "0", "EXCHANGE_LAB_MM": "0", "EXCHANGE_COOKIE_INSECURE": "1",
		"EXCHANGE_DEPOSIT_ENABLED": "1", "EXCHANGE_WITHDRAW_ENABLED": "1", "EXCHANGE_TRADING_ENABLED": "1",
		"EXCHANGE_DEPOSIT_MASTER_SEED": rnd(32), "EXCHANGE_NODE_ORIGIN": e.hub, "EXCHANGE_NODE_TOKEN": e.admin,
		"EXCHANGE_NODE_WATCH_INTERVAL": "2s", "EXCHANGE_NODE_WATCH_MIN_AGE_SEC": "1", "EXCHANGE_CHAIN_FORK_HEIGHT": "2",
		"EXCHANGE_CHAIN_ID": e.chainID, "EXCHANGE_NATIVE_HOT_SEED": e.hotSeed, "EXCHANGE_NATIVE_HOT_SEND": "1",
		"EXCHANGE_NATIVE_HOT_DRAIN_INTERVAL": "2s", "EXCHANGE_NATIVE_HOT_MAX_TX_MINOR": "10000000000",
		"EXCHANGE_NATIVE_HOT_DAILY_CAP_MINOR": "100000000000", "EXCHANGE_CORS_ORIGINS": "http://127.0.0.1:*",
		"EXCHANGE_AUTH_RATE_PER_MIN": "600", "EXCHANGE_BOOK_RATE_PER_MIN": "6000", "EXCHANGE_TRADE_RATE_PER_MIN": "600",
		"EXCHANGE_WITHDRAW_RATE_PER_MIN": "60",
	})
	at("exchange.setup")
	e.ready(p, e.api+"/health")
	e.pass("exchange-api up with lab mint off, real node watch and hot-wallet send")
	for _, f := range []string{"long", "short"} {
		e.section("exchange."+f, func() { e.exCircle(f) })
	}
	e.section("exchange.wallet-bridge", e.bridge)
	if e.spa != "" {
		e.section("exchange.spa", e.spaRun)
	} else {
		e.skip("exchange.spa", "no hackme-exchange checkout given")
	}
	e.section("exchange.compat-audit", func() {
		out, err := exec.Command(filepath.Join(e.bin, "compat-audit"), "-db", dbp).CombinedOutput()
		check(err == nil, "audit: %v %s", err, out)
		e.pass("%s", strings.Join(strings.Fields(string(out)), " "))
	})
}

func (e *env) credit(c *client, want uint64) {
	wait("exchange credit "+hmc(want), 90*time.Second, func() (bool, string) {
		_, r := e.exAdminC().do("POST", "/admin/node-watch-sync", M{})
		got, _ := exBal(c)
		check(got <= want, "over-credit %s > %s", hmc(got), hmc(want))
		return got == want, hmc(got) + " " + js(r)
	})
}

func (e *env) exCircle(f string) {
	id := func(s string) { at("exchange." + f + "." + s) }
	k := e.keys["ex-"+f]
	me, sib := k.form(f), k.form(other(f))

	id("login")
	c := e.loginOK(k, me)
	e.pass("%s challenge signed; session id is legacy-16", f)
	if f == "long" {
		id("login.prefix-only")
		code, m, _ := e.login(k, near(me))
		check(code == 401, "prefix-only login -> %d %s", code, js(m))
		e.pass("401 %s", str(m, "code"))
	}

	id("deposit-credit")
	d := c.ok("GET", "/deposit/address?asset=HMC", nil)
	ds, dl := str(d, "deposit_address"), str(d, "deposit_address_long")
	check(str(d, "account_address") == k.short() && len(ds) == 20 && len(dl) == 68, "deposit: %s", js(d))
	dep := ds
	if f == "long" {
		dep = dl
	}
	e.send(k, me, dep, 40*unit, "la-e2e deposit")
	e.credit(c, 40*unit)
	e.pass("40 HMC from %s account to %s deposit form credited by node watch", f, f)

	id("same-account")
	c2 := e.loginOK(k, sib)
	b2, _ := exBal(c2)
	d2 := c2.ok("GET", "/deposit/address?asset=HMC", nil)
	check(b2 == 40*unit && str(d2, "deposit_address") == ds && str(d2, "deposit_address_long") == dl, "second view differs")
	e.pass("%s login sees the same 40 HMC and deposit addresses", other(f))

	if f == "long" {
		id("deposit.prefix-only")
		e.send(e.faucet, e.faucet.short(), near(dl), 3*unit, "la-e2e forged deposit")
		// A later control deposit proves the watcher has moved past the forged one.
		ck := e.newKey("control")
		cc := e.loginOK(ck, ck.short())
		cd := cc.ok("GET", "/deposit/address?asset=HMC", nil)
		e.send(e.faucet, e.faucet.short(), str(cd, "deposit_address_long"), 3*unit, "la-e2e control deposit")
		e.credit(cc, 3*unit)
		wait("node watch sync", 30*time.Second, func() (bool, string) {
			code, r := e.exAdminC().do("POST", "/admin/node-watch-sync", M{})
			check(code == 200 || code == 409, "node watch sync -> %d %s", code, js(r))
			return code == 200, js(r)
		})
		got, _ := exBal(c)
		check(got == 40*unit, "prefix-only deposit credited: %s", hmc(got))
		code, m := e.exAdminC().do("POST", "/admin/credit", M{"tx_id": "la-e2e-" + rnd(6), "address": near(me), "asset": "HMC", "amount": unit, "reason": "e2e"})
		check(code == 400, "admin credit prefix-only -> %d %s", code, js(m))
		e.pass("on-chain transfer to prefix-only deposit not credited after a later control deposit; admin credit 400 %s", str(m, "code"))
	}

	id("order.place")
	m := c.ok("POST", "/orders", M{"pair": "HMC/USDT", "side": "sell", "type": "limit", "price": 7_300_000, "qty": 30 * unit})
	o := obj(m, "order")
	oid := str(o, "id")
	check(oid != "" && (str(o, "account") == "" || str(o, "account") == k.short()), "order: %s", js(m))
	_, r := exBal(c2)
	check(r == 30*unit, "reserved %s", hmc(r))
	check(strings.Contains(js(c2.ok("GET", "/orders", nil)), oid), "order not visible via other form")
	e.pass("sell 30 HMC reserved; visible via %s login", other(f))

	id("order.cancel")
	c2.ok("DELETE", "/orders/"+oid, nil)
	b, r := exBal(c)
	check(b == 40*unit && r == 0, "after cancel %s/%s", hmc(b), hmc(r))
	e.pass("cancelled via %s login; reserve released", other(f))

	id("withdraw")
	sec := str(c.ok("POST", "/auth/2fa/setup", M{}), "secret_base32")
	if left := 30 - time.Now().Unix()%30; left < 8 { // keep step n-1 inside the window
		time.Sleep(time.Duration(left+1) * time.Second)
	}
	n := time.Now().Unix() / 30
	conf := c.ok("POST", "/auth/2fa/confirm", M{"code": totp(sec, n-1)})
	if t := str(conf, "csrf_token"); t != "" { // enabling 2FA rotates sessions
		c.h["X-CSRF-Token"] = t
	}
	c2 = e.loginOK(k, sib)
	dest := e.newKey("dest-" + f)
	wd := M{"asset": "HMC", "amount": 10 * unit, "destination": dest.form(f), "client_withdraw_id": "la-e2e-wd-" + rnd(6)}
	code, r0 := c.do("POST", "/withdraw", wd)
	check(code == 401, "withdraw without 2FA -> %d %s", code, js(r0))
	if f == "long" {
		code, r1 := c.do("POST", "/withdraw", M{"asset": "HMC", "amount": unit, "destination": near(me),
			"client_withdraw_id": "la-e2e-wd-" + rnd(6), "totp_code": totp(sec, n)})
		check(code == 400 && str(r1, "code") == "self_destination", "prefix-only own withdraw -> %d %s", code, js(r1))
		e.record("exchange.long.withdraw.prefix-only", "PASS", "own-prefix long destination refused 400 "+str(r1, "code"))
	}
	wd["totp_code"] = totp(sec, n)
	w := obj(c.ok("POST", "/withdraw", wd), "withdraw")
	check(str(w, "destination") == dest.form(f), "stored destination %s", js(w))
	fee := uint64(num(w, "fee"))
	var last M
	wait("withdraw completion", 240*time.Second, func() (bool, string) {
		for _, x := range list(c2.ok("GET", "/withdrawals", nil), "withdrawals") {
			if str(x, "id") == str(w, "id") {
				last = x
			}
		}
		check(str(last, "status") != "failed", "withdraw failed: %s", js(last))
		return str(last, "status") == "completed" && e.bal(dest.form(f)) == 10*unit, js(last)
	})
	check(e.bal(dest.form(other(f))) == 0, "withdraw reached sibling")
	b, r = exBal(c2)
	check(b == 30*unit-fee && r == 0, "after withdraw %s/%s fee %s", hmc(b), hmc(r), hmc(fee))
	e.pass("2FA enforced; 10 HMC delivered on chain to exact %s destination; ledger %s", f, hmc(b))
}

func (e *env) bridge() {
	k := e.newKey("bridge")
	p, w := e.wallet("bridge", k)
	defer p.stop()
	w.h["X-HackMe-Exchange-Login"] = "1"
	m := w.ok("POST", "/api/exchange-login/approve", nil)
	_, frag, _ := strings.Cut(str(m, "redirect"), "#hm-login=")
	parts := strings.Split(frag, ".")
	check(len(parts) == 5 && parts[2] == k.long(), "unexpected wallet fragment shape")
	c := newClient(e.api, nil)
	v := c.ok("POST", "/auth/verify", M{"challenge_id": parts[1], "address": parts[2], "pubkey_ed25519": parts[3], "sig_ed25519": parts[4]})
	check(str(v, "address") == k.short(), "bridge session %s", js(v))
	e.pass("desktop node signed long wallet challenge; session legacy-16")
}

func (e *env) spaRun() {
	script := filepath.Join(e.spa, "scripts", "long_address_local_e2e.mjs")
	if _, err := os.Stat(script); err != nil {
		e.skip("exchange.spa", "scripts/long_address_local_e2e.mjs missing in SPA checkout")
		return
	}
	k := e.newKey("spa")
	c := e.loginOK(k, k.short())
	d := c.ok("GET", "/deposit/address?asset=HMC", nil)
	e.send(e.faucet, e.faucet.short(), str(d, "deposit_address_long"), 40*unit, "la-e2e spa deposit")
	e.credit(c, 40*unit)
	p, _ := e.wallet("spa-wallet", k)
	defer p.stop()
	dest := e.newKey("spa-dest")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", script)
	cmd.Dir = e.spa
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "TMPDIR=" + e.work,
		"LA_API=" + e.api, "LA_NODE=http://" + e.addr(3), "LA_HUB=" + e.hub, "LA_SEED_FILE=" + filepath.Join(k.dir, "node_ed25519.seed"),
		"LA_DEST_LONG=" + dest.long(), "LA_DEST_SHORT=" + dest.short(), "LA_OUT=" + e.work}
	if v := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); v != "" {
		cmd.Env = append(cmd.Env, "PLAYWRIGHT_BROWSERS_PATH="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	out, err := cmd.CombinedOutput()
	_ = os.WriteFile(filepath.Join(e.work, "spa.log"), out, 0o600)
	n := 0
	for _, line := range strings.Split(string(out), "\n") {
		var s step
		if strings.HasPrefix(line, "STEP ") && json.Unmarshal([]byte(line[5:]), &s) == nil {
			e.record("spa."+s.ID, s.Status, s.Evidence)
			n++
		}
	}
	check(err == nil && n > 0, "spa driver: %v (see spa.log)", err)
	at("spa.withdraw.on-chain")
	wait("spa withdraws on chain", 240*time.Second, func() (bool, string) {
		l, s := e.bal(dest.long()), e.bal(dest.short())
		return l == 5*unit && s == 5*unit, hmc(l) + "/" + hmc(s)
	})
	e.pass("both SPA withdrawals (5 long + 5 short) delivered to exact accounts")
}

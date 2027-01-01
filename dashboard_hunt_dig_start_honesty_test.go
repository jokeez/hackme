package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestDashboardHuntDigStartHonestyStaticCopy(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if strings.Contains(html, `id="audit-pool-distributed" class="rounded" checked`) {
		t.Fatal("Dig Scan first paint must not check Pool distributed")
	}
	if !strings.Contains(html, `id="audit-pool-distributed" class="rounded"`) {
		t.Fatal("Dig Pool distributed checkbox missing")
	}
	if !strings.Contains(html, `id="hunt-pool-distributed-wrap"`) {
		t.Fatal("Hunt pool checkbox wrap missing")
	}
	if !strings.Contains(html, "Start Hunt campaign") {
		t.Fatal("catalog Hunt pool Start label must remain")
	}
	if !strings.Contains(html, "Inventory Hunt is local-lab only") {
		t.Fatal("inventory hint must say local-lab only")
	}
	if strings.Contains(html, "Uncheck Pool distributed for a local lab inventory Hunt") {
		t.Fatal("inventory hint still tells the operator to uncheck pool after Start already looked like pool Start")
	}

	huntFn := extractJSFunction(html, "submitHuntCampaign")
	if huntFn == "" {
		t.Fatal("submitHuntCampaign missing")
	}
	if !strings.Contains(huntFn, "huntStartPoolDistributed()") {
		t.Fatal("Hunt Start must derive pool_distributed from huntStartPoolDistributed")
	}
	diffIdx := strings.Index(huntFn, "pkg === 'hunt_diff'")
	if diffIdx < 0 {
		t.Fatal("Hunt Start must keep a hunt_diff branch")
	}
	diffFn := huntFn[diffIdx:]
	if end := strings.Index(diffFn, "} else if (mode === 'catalog')"); end > 0 {
		diffFn = diffFn[:end]
	}
	if strings.Contains(diffFn, "body.pool_distributed = true") {
		t.Fatal("hunt_diff Start still forces pool_distributed true")
	}
	if !strings.Contains(diffFn, "body.pool_distributed = false") {
		t.Fatal("hunt_diff Start must send pool_distributed false")
	}

	modeFn := extractJSFunction(html, "syncHuntModeUI")
	if !strings.Contains(modeFn, "syncHuntStartHonesty()") {
		t.Fatal("Hunt mode/SKU changes must resync Start honesty")
	}
	honestyFn := extractJSFunction(html, "syncHuntStartHonesty")
	if honestyFn == "" {
		t.Fatal("syncHuntStartHonesty missing")
	}
	if !strings.Contains(honestyFn, "Start local lab Hunt") || !strings.Contains(honestyFn, "Start coordinator recheck") {
		t.Fatal("inventory and hunt_diff Start labels must not look like catalog pool Start")
	}
	if !strings.Contains(honestyFn, "refreshHuntSpendableHint()") {
		t.Fatal("SKU/mode honesty sync must refresh the spendable hint")
	}
	pkgChange := "syncHuntModeUI(); updateHuntScopeContract(); refreshHuntSpendableHint();"
	if !strings.Contains(html, pkgChange) {
		t.Fatal("hunt-package change must refresh the spendable hint")
	}
	presetFn := extractJSFunction(html, "applyAuditDepthTierPreset")
	if !strings.Contains(presetFn, "tier !== 'wasm_only'") {
		t.Fatal("Dig SKU preset must uncheck pool for Scan")
	}
}

func TestDashboardHuntDigStartHonestyRuntime(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required to execute dashboard honesty helpers")
	}
	script := `
const fs = require('fs');
const html = fs.readFileSync('dashboard.html', 'utf8');
function extract(name) {
  let needle = 'function ' + name + '(';
  let i = html.indexOf(needle);
  if (i < 0) throw new Error('missing ' + name);
  const rest = html.slice(i);
  let depth = 0, started = false;
  for (let j = 0; j < rest.length; j++) {
    if (rest[j] === '{') { depth++; started = true; }
    else if (rest[j] === '}') {
      depth--;
      if (started && depth === 0) return rest.slice(0, j + 1);
    }
  }
  throw new Error('unclosed ' + name);
}
function classList() {
  const s = new Set();
  return {
    add(c) { s.add(c); },
    remove(c) { s.delete(c); },
    toggle(c, on) {
      if (on === undefined) { if (s.has(c)) s.delete(c); else s.add(c); }
      else if (on) s.add(c); else s.delete(c);
    },
    contains(c) { return s.has(c); },
  };
}
function el(id, extra) {
  const node = Object.assign({
    id,
    value: '',
    checked: false,
    disabled: false,
    textContent: '',
    classList: classList(),
    attrs: {},
    setAttribute(k, v) { this.attrs[k] = String(v); },
    getAttribute(k) { return this.attrs[k] == null ? null : this.attrs[k]; },
    closest() { return nodes['hunt-pool-distributed-wrap']; },
  }, extra || {});
  return node;
}
const nodes = {
  'hunt-package': el('hunt-package', { value: 'hunt_lite' }),
  'hunt-mode': el('hunt-mode', { value: 'catalog' }),
  'hunt-catalog-fields': el('hunt-catalog-fields'),
  'hunt-inventory-fields': el('hunt-inventory-fields'),
  'hunt-hire-fields': el('hunt-hire-fields'),
  'hunt-diff-fields': el('hunt-diff-fields'),
  'hunt-pool-distributed': el('hunt-pool-distributed', { checked: true }),
  'hunt-pool-distributed-wrap': el('hunt-pool-distributed-wrap'),
  'btn-hunt-run': el('btn-hunt-run', { textContent: 'Start Hunt campaign' }),
  'hunt-scope-escrow': el('hunt-scope-escrow'),
  'hunt-scope-seeks': el('hunt-scope-seeks'),
  'hunt-spendable-hint': el('hunt-spendable-hint'),
  'audit-depth-tier': el('audit-depth-tier', { value: 'wasm_only' }),
  'audit-budget-hmc': el('audit-budget-hmc', { value: '1' }),
  'audit-runs': el('audit-runs', { value: '64' }),
  'audit-pool-distributed': el('audit-pool-distributed', { checked: true }),
};
global.$ = (id) => nodes[id] || null;
global.document = {
  querySelectorAll() { return []; },
};
global.walletSnapshot = { ordersSpendableHMC: 0, onChainHMC: 0, balanceHMC: 0, ordersEscrowLockedHMC: 0 };
global.fmt = (n, d) => Number(n).toFixed(d);
global.developerTokenCurrent = () => 'tok';
global.adminTokenCurrent = () => 'tok';
global.syncDigSkuCards = () => {};
global.updateAuditBillingStrip = () => {};
global.updateAuditScopeContract = () => {};
global.syncHuntSkuCards = () => {};

eval(extract('huntPackageKey'));
eval(extract('huntPackageNeedHMC'));
eval(extract('huntPoolExecutionAllowed'));
eval(extract('huntStartPoolDistributed'));
eval(extract('refreshHuntSpendableHint'));
eval(extract('updateHuntScopeContract'));
eval(extract('syncHuntStartHonesty'));
eval(extract('syncHuntModeUI'));
eval(extract('applyAuditDepthTierPreset'));

function assert(cond, msg) { if (!cond) throw new Error(msg); }

syncHuntModeUI();
assert(nodes['hunt-pool-distributed'].checked === true, 'catalog Hunt first paint keeps pool checked');
assert(nodes['hunt-pool-distributed'].disabled === false, 'catalog Hunt pool checkbox stays enabled');
assert(nodes['hunt-pool-distributed-wrap'].classList.contains('hidden') === false, 'catalog Hunt pool checkbox stays visible');
assert(nodes['btn-hunt-run'].textContent === 'Start Hunt campaign', 'catalog Hunt keeps pool Start label');
assert(huntStartPoolDistributed() === true, 'catalog Hunt pool Start remains available');

nodes['hunt-mode'].value = 'inventory';
syncHuntModeUI();
assert(nodes['hunt-pool-distributed'].checked === false, 'inventory mode unchecks pool');
assert(nodes['hunt-pool-distributed'].disabled === true, 'inventory mode disables pool');
assert(nodes['hunt-pool-distributed-wrap'].classList.contains('hidden') === true, 'inventory mode hides pool execution');
assert(nodes['btn-hunt-run'].textContent === 'Start local lab Hunt', 'inventory Start must not look like pool Start');
assert(huntPoolExecutionAllowed() === false, 'inventory must not present pool execution');
assert(huntStartPoolDistributed() === false, 'inventory Start must not send pool_distributed');

nodes['hunt-mode'].value = 'catalog';
syncHuntModeUI();
assert(nodes['hunt-pool-distributed'].checked === true, 'returning to catalog restores pool Start');
assert(nodes['btn-hunt-run'].textContent === 'Start Hunt campaign', 'catalog Start label returns');
assert(huntStartPoolDistributed() === true, 'catalog Hunt pool Start remains available after inventory');

nodes['hunt-pool-distributed'].checked = false;
syncHuntModeUI();
assert(huntStartPoolDistributed() === false, 'catalog Hunt with pool unchecked stays local-lab');
assert(nodes['btn-hunt-run'].textContent === 'Start Hunt campaign', 'catalog local-lab keeps Start available');
nodes['hunt-pool-distributed'].checked = true;

nodes['hunt-package'].value = 'hunt_standard';
syncHuntModeUI();
assert(String(nodes['hunt-spendable-hint'].textContent).includes('need ~60 for hunt_standard'), 'SKU change refreshes spendable need');
assert(!String(nodes['hunt-spendable-hint'].textContent).includes('need ~20 for hunt_lite'), 'spendable hint must not keep hunt_lite after another SKU');

nodes['hunt-package'].value = 'hunt_diff';
syncHuntModeUI();
assert(nodes['hunt-pool-distributed'].checked === false, 'hunt_diff unchecks pool');
assert(nodes['hunt-pool-distributed'].disabled === true, 'hunt_diff disables pool');
assert(nodes['hunt-pool-distributed-wrap'].classList.contains('hidden') === true, 'hunt_diff hides pool execution');
assert(nodes['btn-hunt-run'].textContent === 'Start coordinator recheck', 'hunt_diff keeps coordinator Start');
assert(huntStartPoolDistributed() === false, 'hunt_diff must not send pool execution');
assert(String(nodes['hunt-spendable-hint'].textContent).includes('need ~20 for hunt_diff'), 'hunt_diff spendable hint names hunt_diff');

nodes['hunt-package'].value = 'hunt_lite';
nodes['hunt-mode'].value = 'catalog';
syncHuntModeUI();
assert(nodes['hunt-pool-distributed'].checked === true, 'catalog Hunt pool Start restored after hunt_diff');

nodes['audit-depth-tier'].value = 'wasm_only';
nodes['audit-pool-distributed'].checked = true;
applyAuditDepthTierPreset();
assert(nodes['audit-pool-distributed'].checked === false, 'Dig Scan first paint unchecks pool');
nodes['audit-depth-tier'].value = 'wasm_native';
applyAuditDepthTierPreset();
assert(nodes['audit-pool-distributed'].checked === true, 'Dig Audit can present pool');

console.log('ok');
`
	cmd := exec.Command(node, "-e", script)
	cmd.Dir = "."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dashboard honesty helpers: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "ok") {
		t.Fatalf("unexpected honesty helper output: %s", out)
	}
}

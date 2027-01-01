package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestDashboardStartIdentityIsStableForTheSameForm(t *testing.T) {
	raw, err := os.ReadFile("dashboard.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(raw)
	if strings.Contains(html, "newOrdersStartIdempotencyKey('dig')") || strings.Contains(html, "newOrdersStartIdempotencyKey('hunt')") {
		t.Fatal("dashboard Start still mints a per-click key")
	}
	huntFn := extractJSFunction(html, "submitHuntCampaign")
	digFn := extractJSFunction(html, "submitSecurityAudit")
	if huntFn == "" || digFn == "" {
		t.Fatal("dashboard must define Dig and Hunt Start handlers")
	}
	if strings.Contains(huntFn, "Date.now()") && !strings.Contains(huntFn, "formTitle") {
		t.Fatal("Hunt Start identity must not hash a Date.now title")
	}
	if !strings.Contains(huntFn, "dashboardHuntCreateIdentity") || !strings.Contains(huntFn, "body.id = ident.campaignId") {
		t.Fatal("Hunt Start must send a client-stable id derived from the form")
	}
	if !strings.Contains(digFn, "dashboardDigCreateIdentity") || !strings.Contains(digFn, "body.campaign_id = ident.campaignId") {
		t.Fatal("Dig Start must send a client-stable campaign_id derived from the form")
	}
	if !strings.Contains(huntFn, "setOrdersStartBusy(startBtn, true)") && !strings.Contains(html, "setOrdersStartBusy(startBtn, true)") {
		t.Fatal("dashboard Start must stay busy while in flight")
	}

	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is required to execute dashboard identity helpers")
	}
	script := `
const fs = require('fs');
const html = fs.readFileSync('dashboard.html', 'utf8');
function extract(name) {
  let needle = 'async function ' + name + '(';
  let i = html.indexOf(needle);
  if (i < 0) {
    needle = 'function ' + name + '(';
    i = html.indexOf(needle);
  }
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
global.window = global;
eval(extract('ordersStartIdentityHex'));
eval(extract('dashboardDigCreateIdentity'));
eval(extract('dashboardHuntCreateIdentity'));
(async () => {
  const a = await dashboardDigCreateIdentity(['wave', 'wasm_only', 'scan_smoke']);
  const b = await dashboardDigCreateIdentity(['wave', 'wasm_only', 'scan_smoke']);
  const c = await dashboardDigCreateIdentity(['other', 'wasm_only', 'scan_smoke']);
  if (a.campaignId !== b.campaignId || a.idem !== b.idem) throw new Error('Dig identity changed for the same Start');
  if (a.campaignId === c.campaignId) throw new Error('Dig identity ignored a form change');
  if (!a.campaignId.startsWith('dig-dash-') || a.campaignId.length < 8) throw new Error('Dig campaign id shape');
  const h1 = await dashboardHuntCreateIdentity(['wave', 'hunt_lite', 'catalog', 'jsmn']);
  const h2 = await dashboardHuntCreateIdentity(['wave', 'hunt_lite', 'catalog', 'jsmn']);
  const h3 = await dashboardHuntCreateIdentity(['wave', 'hunt_lite', 'catalog', 'cjson']);
  if (h1.campaignId !== h2.campaignId || h1.idem !== h2.idem) throw new Error('Hunt identity changed for the same Start');
  if (h1.campaignId === h3.campaignId) throw new Error('Hunt identity ignored a target change');
  if (!h1.campaignId.startsWith('hunt-dash-') || h1.campaignId.length < 8) throw new Error('Hunt campaign id shape');
  console.log('ok', a.campaignId, h1.campaignId);
})().catch((err) => { console.error(err); process.exit(1); });
`
	cmd := exec.Command(node, "-e", script)
	cmd.Dir = "."
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dashboard identity helpers: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "ok ") {
		t.Fatalf("unexpected identity helper output: %s", out)
	}
}

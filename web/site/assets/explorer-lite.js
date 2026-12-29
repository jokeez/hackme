function poolStatsGHs(j) {
  if (!j || typeof j !== 'object') return null;
  const delivered = Number(j.pool_hashrate_gh_s_delivered);
  if (Number.isFinite(delivered) && delivered > 0) return delivered;
  const kind = String(j.pool_hashrate_kind || "");
  if (kind === "delivered_verified_shares_10m") {
    const gh = Number(j.pool_hashrate_gh_s ?? j.hashrate_gh_s);
    if (Number.isFinite(gh) && gh > 0) return gh;
    // /api/pool/stats.hashrate is MiningPoolStats H/s, not GH/s.
    const raw = Number(j.hashrate);
    if (Number.isFinite(raw) && raw > 0) return raw > 1e6 ? raw / 1e9 : raw;
  }
  return null;
}
function summarizePool(j) {
  if (!j || typeof j !== 'object') return '—';
  const gh = poolStatsGHs(j);
  const miners = j.miners ?? j.workers_online ?? j.online;
  const tip = j.tip_height ?? j.height ?? j.canonical_tip_height;
  const parts = [];
  if (gh != null) parts.push('hash ' + Number(gh).toFixed(3) + ' GH/s');
  if (miners != null) parts.push('miners ' + miners);
  if (tip != null) parts.push('tip ' + tip);
  return parts.length ? parts.join(' · ') : 'pool stats loaded';
}
function summarizeWork(j) {
  if (!j || typeof j !== 'object') return '—';
  const online = j.workers_online;
  const count = j.workers_count;
  const payout = j.total_payout_hmc;
  const parts = [];
  if (online != null) parts.push('live ' + online);
  if (count != null) parts.push('workers ' + count);
  if (payout != null) parts.push('payout ' + Number(payout).toFixed(2) + ' HMC');
  return parts.length ? parts.join(' · ') : 'work stats loaded';
}
async function loadJSON(url, id, summaryId, summarize) {
  const el = document.getElementById(id);
  const sum = summaryId ? document.getElementById(summaryId) : null;
  try {
    const r = await fetch(url, { cache: 'no-store' });
    const t = await r.text();
    if (!r.ok) throw new Error('HTTP ' + r.status + ' ' + t.slice(0, 120));
    try {
      const j = JSON.parse(t);
      el.textContent = JSON.stringify(j, null, 2);
      if (sum && summarize) sum.textContent = summarize(j);
    } catch {
      el.textContent = t;
      if (sum) sum.textContent = 'raw response';
    }
  } catch (e) {
    const msg = String(e && e.message ? e.message : e);
    el.textContent = msg;
    if (sum) sum.textContent = msg;
  }
}
function esc(s) {
  return String(s || '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;');
}
function fmtHmc(units) {
  const n = Number(units || 0) / 1e8;
  if (!Number.isFinite(n)) return '0.00000000';
  return n.toLocaleString(undefined, { minimumFractionDigits: 8, maximumFractionDigits: 8 });
}
async function findAddr() {
  const input = document.getElementById('addrInput');
  const out = document.getElementById('addrResult');
  const addr = String((input && input.value) || '').trim();
  if (!addr) return;
  out.textContent = 'loading…';
  try {
    const r = await fetch('/pool/api/address/' + encodeURIComponent(addr), { cache: 'no-store' });
    if (!r.ok) {
      out.textContent = 'not found (HTTP ' + r.status + ')';
      return;
    }
    const j = await r.json();
    const units = Number(j.balance_units || 0);
    const hmc = fmtHmc(units);
    out.innerHTML =
      '<div class="addr-balance">' +
        '<span class="amt">' + esc(hmc) + '</span><span class="unit">HMC</span>' +
        '<span class="sub mono">' + esc(String(j.address || addr)) + '</span>' +
      '</div>' +
      '<div class="addr-meta">' +
        '<div class="k">Units</div><div class="v">' + esc(Math.trunc(units).toLocaleString()) + '</div>' +
        '<div class="k">Next nonce</div><div class="v">' + esc(String(j.next_nonce || 0)) + '</div>' +
        '<div class="k">Source</div><div class="v">' + esc(String(j.source || '—')) + '</div>' +
      '</div>' +
      '<details><summary class="subtle" style="cursor:pointer">Raw JSON</summary><pre class="ex-lite-pre" style="margin-top:0.55rem">' +
        esc(JSON.stringify(Object.assign({}, j, { balance_hmc_estimate: (units / 1e8).toFixed(8) }), null, 2)) +
      '</pre></details>';
  } catch (e) {
    out.textContent = String(e && e.message ? e.message : e);
  }
}
async function boot() {
  const st = document.getElementById('status');
  try {
    const r = await fetch('/api/status', { cache: 'no-store' });
    const j = await r.json();
    const ver = j.version || j.Version || '—';
    st.textContent = 'node ' + ver + (j.commit && j.commit !== 'nogit' ? ' · ' + String(j.commit).slice(0, 8) : '') + ' · ok';
  } catch (e) {
    st.textContent = 'status unavailable';
  }
  const btn = document.getElementById('addrFind');
  const inp = document.getElementById('addrInput');
  if (btn) btn.addEventListener('click', () => { void findAddr(); });
  if (inp) inp.addEventListener('keydown', (ev) => {
    if (ev.key === 'Enter') { ev.preventDefault(); void findAddr(); }
  });
  try {
    const sp = new URLSearchParams(location.search || '');
    const addr = String(sp.get('addr') || sp.get('address') || '').trim();
    if (addr && inp) {
      inp.value = addr;
      void findAddr();
    }
  } catch (_) {}
  await Promise.all([
    loadJSON('/pool/coordinator/api/pool/stats', 'poolStats', 'poolStatsSummary', summarizePool),
    loadJSON('/pool/coordinator/api/work/stats', 'workStats', 'workStatsSummary', summarizeWork),
  ]);
}
boot();

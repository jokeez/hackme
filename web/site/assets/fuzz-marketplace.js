const COORD = '/pool/coordinator';
let allCampaigns = [];
let fleetCapacity = null;

function isNoise(c) {
  const id = String(c.id || '');
  const title = String(c.title || '').toLowerCase();
  if (id.startsWith('pool-sync-gate') || id.includes('pool-sync-gate') || id.startsWith('pool-sync-node-')) return true;
  if (id.endsWith('-probe') || title === 'probe' || title === 'pool-sync-gate' || title === 'gate-audit') return true;
  return false;
}

function fmtEtaSec(sec) {
  const n = Number(sec);
  if (!Number.isFinite(n)) return '—';
  if (n < 0) return 'warming';
  if (n === 0) return 'done';
  if (n < 120) return '~' + Math.ceil(n) + 's';
  if (n < 7200) return '~' + Math.ceil(n / 60) + 'm';
  return '~' + (n / 3600).toFixed(1) + 'h';
}

function etaForCampaign(c) {
  if (c && c.eta_sec_fleet != null) return fmtEtaSec(c.eta_sec_fleet);
  const bud = Number(c && c.budget_runs);
  const done = Number(c && c.runs_done);
  const sph = fleetCapacity && Number(fleetCapacity.est_shards_per_hour);
  if (!(bud > 0) || !(sph >= 1)) return '—';
  const rem = Math.max(0, bud - (Number.isFinite(done) ? done : 0));
  if (rem === 0) return 'done';
  return fmtEtaSec((rem / sph) * 3600);
}

function renderRows(rows) {
  const body = document.getElementById('campaigns-body');
  if (!rows.length) {
    body.innerHTML = '<tr><td colspan="7">' +
      '<div class="fm-empty">' +
      '<p><strong>Nothing is running at this moment.</strong></p>' +
      '<p class="subtle">The board fills as soon as a campaign starts. ' +
      'Order one on <a href="./orders.html">Orders</a>, or bring a public open-source ' +
      'repository to <a href="./fuzz-week.html">Free Fuzz Week</a> while it is open.</p>' +
      '</div></td></tr>';
    return;
  }
  body.innerHTML = rows.slice(0, 80).map(c => `<tr>
      <td><code>${escapeHtml(String(c.id || ''))}</code></td>
      <td>${escapeHtml(c.title || '')}</td>
      <td>${escapeHtml(String(c.status || ''))}</td>
      <td>${c.runs_done || 0} / ${c.budget_runs || 0}</td>
      <td>${escapeHtml(etaForCampaign(c))}</td>
      <td>${c.findings || 0}</td>
      <td>${c.budget_hmc ? Number(c.budget_hmc).toFixed(2) : '—'}</td>
    </tr>`).join('');
}

function paintFleet(cap) {
  const el = document.getElementById('fleet-capacity');
  if (!el) return;
  fleetCapacity = cap || null;
  if (!cap) {
    el.textContent = '';
    return;
  }
  const hyb = Number(cap.hybrid_workers_online || 0);
  const dig = Number(cap.dig_only_workers_online || 0);
  const ghs = Number(cap.fleet_hashrate_gh_s || 0);
  const sph = Number(cap.est_shards_per_hour || 0);
  const ghsTxt = ghs >= 10 ? ghs.toFixed(0) : ghs.toFixed(1);
  const sphTxt = sph >= 10 ? Math.round(sph) : sph.toFixed(1);
  const machines = hyb + dig;
  el.textContent = machines > 0
    ? `${machines} machines online (${hyb} fuzzing + mining, ${dig} mining only) · ~${ghsTxt} GH/s · about ${sphTxt} fuzzing shards an hour`
    : 'No worker machines are online right now, so nothing can start.';
}

// Totals come from the pool's own counters. They used to be derived from the campaign
// list, which only ever carries planned/running jobs — so a quiet moment rendered as
// "0 total campaigns" on a pool that had run more than a thousand.
function paintStats(st) {
  const num = (v) => Number(v || 0).toLocaleString('en-US');
  const set = (id, v) => { const el = document.getElementById(id); if (el) el.textContent = v; };
  if (!st || !st.ok) {
    ['fm-total', 'fm-work', 'fm-running', 'fm-pending'].forEach(id => set(id, '—'));
    return;
  }
  set('fm-total', num(st.campaigns_total));
  set('fm-work', num(st.work_done));
  set('fm-running', num(st.campaigns_running));
  set('fm-pending', num(st.work_pending));
  const runEl = document.getElementById('fm-running');
  if (runEl && runEl.parentElement) {
    runEl.parentElement.classList.toggle('fm-live', Number(st.campaigns_running || 0) > 0);
  }
}

async function load() {
  const body = document.getElementById('campaigns-body');
  try {
    const [stRes, listRes] = await Promise.allSettled([
      fetch(COORD + '/api/fuzz/pool/stats').then(r => r.json()),
      fetch(COORD + '/api/fuzz/pool/campaigns/list').then(r => r.json()),
    ]);
    const st = stRes.status === 'fulfilled' ? stRes.value : null;
    const list = listRes.status === 'fulfilled' ? listRes.value : null;
    allCampaigns = (list && list.campaigns) || [];
    if (st) paintStats(st);
    else paintStats(null);
    // Public marketplace callers do not receive fleet_capacity. Leave the fleet line empty.
    paintFleet(null);
    renderRows(allCampaigns.filter(c => !isNoise(c)));
  } catch (e) {
    paintStats(null);
    body.innerHTML = '<tr><td colspan="7">Could not load pool data — ' +
      escapeHtml(String(e && e.message ? e.message : e)) + '</td></tr>';
  }
}

function escapeHtml(s) {
  return s.replace(/&/g,'&amp;').replace(/</g,'&lt;').replace(/>/g,'&gt;');
}

document.getElementById('btn-refresh').addEventListener('click', load);
load();

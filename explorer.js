const $ = (id) => document.getElementById(id);
const fmtTs = (u) => !u ? "—" : new Date(Number(u) * 1000).toISOString().replace("T"," ").replace(".000Z","Z");
const fmtDurShort = (sec) => {
  const s = Math.max(0, Math.floor(Number(sec) || 0));
  if (s < 60) return s + 's';
  if (s < 3600) return Math.floor(s / 60) + 'm';
  if (s < 86400) return Math.floor(s / 3600) + 'h';
  return Math.floor(s / 86400) + 'd';
};
const fmtGh = (gh) => {
  const n = Number(gh) || 0;
  if (!(n > 0)) return '—';
  if (n >= 100) return n.toFixed(0);
  if (n >= 10) return n.toFixed(1);
  if (n >= 1) return n.toFixed(2);
  return n.toFixed(3);
};
const short = (s, n=16) => { s = String(s || ""); return s.length > n ? s.slice(0,n) + "…" : s; };
const hmc = (u) => (Number(u || 0) / 1e8).toFixed(8);
const esc = (s) => String(s || '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;');
function blockHashFull(b) {
  const full = String((b && (b.hash || b.block_hash || '')) || '').trim();
  if (full && !full.includes('…') && !full.endsWith('...')) return full;
  return '';
}
function copyText(v) {
  const t = String(v || '').trim();
  if (!t) return;
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard.writeText(t).catch(() => {});
    return;
  }
  const ta = document.createElement('textarea');
  ta.value = t;
  ta.style.position = 'fixed';
  ta.style.left = '-9999px';
  document.body.appendChild(ta);
  ta.select();
  try { document.execCommand('copy'); } catch (_) {}
  document.body.removeChild(ta);
}
/** Public nginx proxies pool APIs under /pool/api; node adds coordinator token server-side. */
function apiUrl(path) {
  const p = path.startsWith('/') ? path : '/' + path;
  const host = String(location.hostname || '').toLowerCase();
  if (host === 'hackme.tech' || host === 'www.hackme.tech' || String(location.pathname || '').indexOf('/pool/') === 0) {
    return '/pool/api' + p;
  }
  return '/api' + p;
}
const isPublicWallet = (v) => String(v || '').trim().startsWith('HMC-');
const displayMinerFromBlock = (v) => {
  const t = String(v || '').trim();
  return t ? t : 'not available';
};

function renderLookupCard(title, rows) {
  const htmlRows = rows.map((r) =>
    '<div class="result-key">' + esc(r.key) + '</div>' +
    '<div class="result-val ' + (r.highlight ? 'result-highlight' : '') + ' mono">' + esc(r.value) + '</div>'
  ).join('');
  return '<section class="result-card"><div class="result-title">' + esc(title) + '</div><div class="result-grid">' + htmlRows + '</div></section>';
}

let pollInFlight = false;
/** Filled by refreshTop for refreshBlocks: note when canonical tip ≠ local blocks source. */
let explorerBlocksSyncNote = '';

function fetchJsonTimeout(path, ms) {
  const ctrl = new AbortController();
  const t = setTimeout(() => ctrl.abort(), ms);
  return fetch(path, { cache: 'no-store', signal: ctrl.signal })
    .finally(() => clearTimeout(t));
}

/** Match dashboard: GH/s below 1 TH/s (0.116 TH/s → ~116 GH/s). */
function fmtPoolAggTHS(ths) {
  const th = Number(ths);
  if (!Number.isFinite(th) || th <= 0) return '—';
  if (th < 1) {
    const gh = th * 1000;
    const ghStr = gh < 0.01 ? gh.toFixed(4) : (gh < 1 ? gh.toFixed(2) : gh.toFixed(1));
    return ghStr + ' GH/s';
  }
  return (th < 1 ? th.toFixed(3) : th.toFixed(2)) + ' TH/s';
}

/** Exact M when known; else wall hashrate (public edges redact target_mod / pool_target_mod). */
function fmtWallHashFromGh(gh) {
  const g = Number(gh);
  if (!Number.isFinite(g) || g <= 0) return '—';
  if (g >= 1000) return (g / 1000).toFixed(2) + ' TH/s';
  if (g >= 1) return g.toFixed(2) + ' GH/s';
  return (g * 1000).toFixed(0) + ' MH/s';
}

let lastExplorerPoolTM = 0;
let lastExplorerPoolGh = 0;
let lastExplorerPoolSrc = '';
let lastExplorerPoolMiners = 0;
let lastExplorerPoolWorkers = 0;
// Match dashboard: ignore chain solo floor (251) as pool M.
const POOL_TARGET_MOD_FLOOR = 2000000;

function explorerKnownCount() {
  for (let i = 0; i < arguments.length; i++) {
    const n = Number(arguments[i]);
    if (Number.isFinite(n) && n > 0) return n;
  }
  return 0;
}

function paintExplorerPoolLane(opts) {
  const o = opts || {};
  const tmRaw = Number(o.targetMod || 0);
  const tmIn = tmRaw >= POOL_TARGET_MOD_FLOOR ? tmRaw : 0;
  const ghIn = Number(o.hashGh || 0);
  const thIn = Number(o.hashTH || 0);
  let miners = explorerKnownCount(o.miners, o.workers_online, o.workers);
  let wk = explorerKnownCount(o.workers, o.workers_online, o.miners);
  if (miners > 0) lastExplorerPoolMiners = miners;
  if (wk > 0) lastExplorerPoolWorkers = wk;
  if (!(miners > 0)) miners = lastExplorerPoolMiners;
  if (!(wk > 0)) wk = lastExplorerPoolWorkers;
  if (!(miners > 0) && wk > 0) miners = wk;
  const src = String(o.src || '').trim();
  const loadHint = Number(o.loadHint || 0);
  const loadCapped = o.loadCapped === true;
  if (tmIn > 0) {
    lastExplorerPoolTM = tmIn;
    if (src) lastExplorerPoolSrc = src;
  }
  let poolGh = ghIn;
  if (!(poolGh > 0) && thIn > 0) poolGh = thIn * 1000;
  if (poolGh > 0) lastExplorerPoolGh = poolGh;
  const poolTM = tmIn > 0 ? tmIn : lastExplorerPoolTM;
  if (!(poolGh > 0)) poolGh = lastExplorerPoolGh;
  const ptEl = $('kpi-pool-target');
  const lab = $('kpi-pool-target-label');
  const poolStrip = $('kpi-pool-strip');
  if (ptEl) {
    if (poolTM > 0) {
      ptEl.textContent = String(poolTM);
      ptEl.title = (src || lastExplorerPoolSrc)
        ? ('target_mod from ' + (src || lastExplorerPoolSrc))
        : 'pool target_mod';
      if (lab) lab.textContent = 'PoH target (pool)';
    } else if (poolGh > 0) {
      ptEl.textContent = fmtWallHashFromGh(poolGh);
      ptEl.title = 'Exact pool M redacted on public edge — wall hashrate proxy';
      if (lab) lab.textContent = 'Pool hashrate';
    } else {
      ptEl.textContent = '—';
      ptEl.title = 'pool target unavailable';
      if (lab) lab.textContent = 'PoH target (pool)';
    }
  }
  if (poolStrip) {
    if (poolTM > 0 || poolGh > 0) {
      const thLbl = poolGh > 0 ? fmtPoolAggTHS(poolGh / 1000) : '—';
      const minerLbl = miners > 0 ? ('miners ' + miners) : 'miners n/a';
      const wkLbl = wk > 0 ? ('workers ' + wk) : '';
      if (poolTM > 0) {
        poolStrip.textContent = 'pool: target ' + poolTM + ' · hash ' + thLbl + ' · ' + minerLbl + (wkLbl ? (' · ' + wkLbl) : '');
      } else {
        poolStrip.textContent = 'pool: hash ' + thLbl + ' · M redacted · ' + minerLbl + (wkLbl ? (' · ' + wkLbl) : '');
      }
      poolStrip.className = 'badge ok';
      let poolTitle = src || lastExplorerPoolSrc
        ? ('lane from ' + (src || lastExplorerPoolSrc))
        : 'pool lane';
      if (poolTM > 0 && loadHint > poolTM * 1.02) {
        poolTitle += ' · load hint ~' + loadHint + (loadCapped ? ' (applied M capped)' : '');
      }
      if (!(poolTM > 0) && poolGh > 0) {
        poolTitle += ' · public edge omits exact target_mod';
      }
      poolStrip.title = poolTitle;
    } else {
      poolStrip.textContent = 'pool: target unavailable (metrics/work fallback empty)';
      poolStrip.className = 'badge warn';
      poolStrip.title = String(o.error || 'no pool M / hashrate yet');
    }
  }
}

function applyStatusPayload(s) {
    if (!s || typeof s !== 'object') return;
    const localTip = Number(s.tip_height || 0);
    const localHash = String(s.tip_hash || '').trim();
    const canonTip = Number(s.canonical_tip_height || 0);
    const canonHash = String(s.canonical_tip_hash || '').trim();
    const canonOk = !!(s.canonical_tip_ok && canonTip > 0 && canonHash.length > 0);
    const netMode = !!s.network_mode_active;
    const emptyLocal = canonOk && localTip === 0 && canonTip > 0;
    const diverged = canonOk && localTip > 0 && canonTip > 0 && localTip !== canonTip;
    const useCanonPrimary = netMode && canonOk;
    let primaryH = localTip;
    let primaryHash = localHash;
    let primaryLabel = 'This node ledger';
    if (useCanonPrimary) {
      primaryH = canonTip;
      primaryHash = canonHash;
      primaryLabel = 'Public canonical chain (pool / peer)';
    } else if (netMode && !canonOk) {
      primaryLabel = 'Node tip (canonical unavailable — check pool URL / network)';
    }
    $('kpi-height').textContent = String(primaryH || 0);
    const tipEl = $('kpi-tip');
    if (tipEl) {
      tipEl.textContent = short(primaryHash || '—', 22);
      tipEl.title = primaryHash ? (primaryHash + ' · click to copy full tip') : '';
      tipEl.dataset.hash = primaryHash || '';
      tipEl.style.cursor = primaryHash ? 'pointer' : '';
      tipEl.onclick = primaryHash ? (() => copyText(primaryHash)) : null;
    }
    paintExplorerPoolLane({
      targetMod: Number(s.pool_target_mod || 0),
      hashTH: Number(s.pool_global_hashrate_th_s || 0),
      hashGh: Number(s.pool_hashrate_gh_s || 0),
      miners: explorerKnownCount(s.pool_total_miners, s.miners, s.workers_online, s.pool_workers_count),
      workers: explorerKnownCount(s.pool_workers_count, s.workers_online, s.miners, s.pool_total_miners),
      workers_online: explorerKnownCount(s.workers_online, s.miners, s.pool_total_miners, s.pool_workers_count),
      src: String(s.pool_lane_mode || '') === 'hashrate'
        ? 'status · public hashrate lane'
        : (String(s.pool_target_mod_source || '').trim() || 'status'),
      loadHint: Number(s.pool_target_mod_load_hint || 0),
      loadCapped: s.pool_target_mod_load_capped === true,
      error: s.pool_work_stats_error || s.pool_network_stats_error || '',
    });
    const hLab = $('kpi-height-label');
    const tLab = $('kpi-tip-label');
    const hCard = $('kpi-height-card');
    const tCard = $('kpi-tip-card');
    if (hLab) hLab.textContent = useCanonPrimary ? 'Chain height (canonical)' : 'Chain height';
    if (tLab) tLab.textContent = useCanonPrimary ? 'Chain head hash (canonical)' : 'Chain head hash';
    const pairTitle = primaryLabel + ' — height and head hash always match the same source.';
    if (hCard) hCard.title = pairTitle;
    if (tCard) tCard.title = pairTitle;
    const secRow = $('kpi-secondary-row');
    if (secRow) {
      secRow.style.display = 'none';
      secRow.setAttribute('aria-hidden', 'true');
    }
    if (useCanonPrimary && (emptyLocal || diverged)) {
      explorerBlocksSyncNote = emptyLocal
        ? ('Recent blocks: node ledger empty while canonical height is ' + canonTip + '. Pool mining still works; block list prefers canonical when available.')
        : ('Recent blocks: node height ' + localTip + ' vs canonical ' + canonTip + '. Prefer public /explorer or wait for pool tip.');
    } else {
      explorerBlocksSyncNote = '';
    }
    const net = $('kpi-net-state');
    const source = $('kpi-data-source');
    const policy = $('kpi-policy-hash');
    if (net) {
      const mode = s.network_mode_active ? 'network mode' : 'solo mode';
      net.textContent = 'node status: ' + mode;
      net.className = 'badge ' + (s.network_mode_active ? 'ok' : 'warn');
    }
    const chainSync = $('kpi-chain-sync');
    const minProd = $('kpi-mining-producer');
    if (chainSync) {
      if (useCanonPrimary && emptyLocal) {
        chainSync.textContent = 'chain sync: node empty · canonical ' + canonTip;
        chainSync.className = 'badge warn';
      } else if (useCanonPrimary && canonOk && !diverged) {
        chainSync.textContent = 'chain sync: aligned with canonical';
        chainSync.className = 'badge ok';
      } else if (useCanonPrimary && diverged) {
        chainSync.textContent = 'chain sync: node behind canonical (KPIs show network tip)';
        chainSync.className = 'badge warn';
      } else if (netMode && !canonOk) {
        chainSync.textContent = 'chain sync: canonical tip unavailable';
        chainSync.className = 'badge warn';
      } else {
        chainSync.textContent = 'chain sync: standalone ledger (not public-joined)';
        chainSync.className = 'badge warn';
      }
    }
    if (minProd) {
      minProd.textContent = 'local WASM producer: ' + (s.mining ? 'running' : 'idle');
      minProd.className = 'badge ' + (s.mining ? 'ok' : 'warn');
    }
    const rel = $('kpi-release');
    if (rel) {
      const ver = String(s.version || 'dev').trim();
      rel.textContent = 'release: ' + (ver.length > 18 ? ver.slice(0, 16) + '…' : ver);
      rel.className = 'badge ok';
      rel.title = ver;
    }
    if (source) {
      if (useCanonPrimary) {
        if (emptyLocal) {
          source.textContent = 'tip view: canonical ' + canonTip + ' · node empty';
          source.className = 'badge warn';
          source.title = 'KPIs show public chain. Block list uses canonical/auto when available.';
        } else if (diverged) {
          source.textContent = 'tip view: canonical · node ' + localTip;
          source.className = 'badge warn';
          source.title = 'Top row shows the public chain tip.';
        } else {
          source.textContent = 'tip view: canonical matches node ' + localTip;
          source.className = 'badge ok';
          source.title = 'Node and canonical tips are the same height.';
        }
      } else {
        source.textContent = 'tip view: this node · height ' + localTip;
        source.className = 'badge ' + (netMode && !canonOk ? 'warn' : 'ok');
        source.title = netMode && !canonOk
          ? 'Network mode is on but canonical tip could not be read; KPIs show this node only.'
          : 'Height and hash are from this node.';
      }
    }
    if (policy) {
      const ph = String((s.economics && s.economics.policy_hash) || '');
      const shortPh = ph ? (ph.slice(0, 12) + '…') : 'n/a';
      policy.textContent = 'policy: ' + shortPh;
      policy.className = 'badge ' + (ph ? 'ok' : 'warn');
      policy.title = ph || 'Policy hash unavailable';
    }
    const p2pLagEl = $('kpi-p2p-lag');
    if (p2pLagEl) {
      const ns = s.network_sync || {};
      const p2pOn = !!ns.p2p_enabled;
      if (!p2pOn) {
        p2pLagEl.style.display = 'none';
        p2pLagEl.textContent = 'peer lag: n/a';
        p2pLagEl.title = 'Peer sync off — pool mining does not need it.';
      } else {
        const ph = ns.p2p_sync_hint || {};
        const lag = Number(ph.lag_blocks || 0);
        const bg = Number(ns.background_sync_interval_sec || 0);
        p2pLagEl.style.display = '';
        if (lag > 0) {
          p2pLagEl.textContent = 'peer lag: ' + lag + ' blocks' + (bg > 0 ? ' · auto-sync ' + bg + 's' : '');
          p2pLagEl.className = 'badge warn';
          p2pLagEl.title = 'This node behind a healthy peer. Pool KPIs still use the network tip.';
        } else {
          p2pLagEl.textContent = 'peer lag: aligned' + (bg > 0 ? ' · sync ' + bg + 's' : '');
          p2pLagEl.className = 'badge ok';
          p2pLagEl.title = 'Node height matches peer snapshot (or no peer data yet).';
        }
      }
    }
}

function applyWorkStatsPayload(j) {
  if (!j || typeof j !== 'object') return;
  const pd = (j.pool_display && typeof j.pool_display === 'object') ? j.pool_display : null;
  let poolGh = Number(j.pool_hashrate_gh_s_delivered || 0);
  const kind = String(j.pool_hashrate_kind || "");
  if (!(poolGh > 0) && kind === "delivered_verified_shares_10m") {
    poolGh = Number(j.pool_hashrate_gh_s || 0);
    if (!(poolGh > 0) && pd) poolGh = Number(pd.hashrate_gh_s || 0);
    if (!(poolGh > 0)) {
      const hs = Number(j.hashrate_hs || 0);
      if (hs > 0) poolGh = hs / 1e9;
    }
  }
  // Do not fall back to summing named-fleet board cards: that display Σ is not delivered search work.
  const workersN = explorerKnownCount(
    j.miners,
    j.workers_online,
    pd && pd.workers_online,
    pd && pd.miners
  );
  paintExplorerPoolLane({
    targetMod: Number(j.target_mod || 0),
    hashGh: poolGh,
    hashTH: Number(j.pool_global_hashrate_th_s || 0),
    miners: workersN,
    workers: workersN,
    workers_online: workersN,
    src: (pd && String(pd.mode || '') === 'hashrate')
      ? 'work/stats · public hashrate lane'
      : 'work/stats',
    loadHint: Number(j.target_mod_load_hint || 0),
    loadCapped: j.target_mod_load_capped === true,
  });
}

function applyMetricsPayload(m) {
  if (!m || typeof m !== 'object') return;
  const tm = Number(m.mining_target_mod || 0);
  // Fill exact M when status/work redacted it (dashboard metrics fallback parity).
  paintExplorerPoolLane({
    targetMod: tm,
    hashGh: Number(m.mining_gpu_total_ghs || m.pool_hashrate_gh_s || 0),
    src: tm > 0 ? 'metrics.mining_target_mod' : '',
  });
}

async function refreshTop() {
  explorerBlocksSyncNote = '';
  const stamp = () => {
    if ($('kpi-updated')) $('kpi-updated').textContent = new Date().toISOString().replace('T', ' ').slice(0, 19) + 'Z';
  };
  const applyLite = fetchJsonTimeout(apiUrl('/status?lite=1'), 4000).then(async (liteR) => {
    if (liteR && liteR.ok) applyStatusPayload(await liteR.json());
  }).catch(() => {});
  const applyPool = fetchJsonTimeout(apiUrl('/tx/pool'), 5000).then(async (poolR) => {
    if (!poolR || !poolR.ok) return;
    const p = await poolR.json();
    if ($('kpi-txpool')) $('kpi-txpool').textContent = String((p.txs || []).length);
  }).catch(() => {});
  const applyWork = fetchJsonTimeout(apiUrl('/work/stats'), 6000).then(async (workR) => {
    if (workR && workR.ok) applyWorkStatsPayload(await workR.json());
  }).catch(() => {});
  // Metrics can take hundreds of ms on a cold hub; do not hold the height paint for it.
  void fetchJsonTimeout(apiUrl('/metrics'), 8000).then(async (metricsR) => {
    if (metricsR && metricsR.ok) applyMetricsPayload(await metricsR.json());
  }).catch(() => {});
  try {
    await Promise.all([applyLite, applyPool, applyWork]);
    stamp();
  } catch (e) {
    if ($('kpi-updated')) $('kpi-updated').textContent = 'refresh error';
    const net = $('kpi-net-state');
    if (net) { net.textContent = 'node status: error'; net.className = 'badge warn'; }
  }
  void fetchJsonTimeout(apiUrl('/status'), 20000).then(async (statusR) => {
    if (statusR && statusR.ok) applyStatusPayload(await statusR.json());
  }).catch(() => {});
  void fetchJsonTimeout(apiUrl('/wallet'), 4000).then(async (wr) => {
    const meta = $('explorer-wallet-path');
    if (!meta || !wr || !wr.ok) return;
    try {
      const j = await wr.json();
      const db = j.database_file ? String(j.database_file) : '';
      const fee = j.transfer_fee_platform_address ? String(j.transfer_fee_platform_address) : '';
      meta.textContent = (db ? ('Wallet DB: ' + db) : 'Wallet DB: (see /api/wallet)') +
        (fee ? (' · transfer fee platform addr: ' + fee) : '');
    } catch (_) {}
  }).catch(() => {});
}

async function refreshWorkers() {
  const tb = $('workers-body');
  const note = $('workers-note');
  if (!tb) return;
  try {
    const r = await fetchJsonTimeout(apiUrl('/work/stats?details=1'), 8000);
    if (!r.ok) throw new Error('HTTP ' + r.status);
    const j = await r.json();
    const workers = j.workers || {};
    const ids = Object.keys(workers).sort();
    tb.innerHTML = '';
    if (!ids.length) {
      tb.innerHTML = '<tr><td colspan="8" class="muted">no workers on coordinator</td></tr>';
      const headingEmpty = $('workers-heading');
      if (headingEmpty) headingEmpty.textContent = 'Coordinator workers';
      if (note) note.textContent = 'Pool miners = payout addresses; coord workers = registered rigs on coordinator.';
      return;
    }
    const sampleUnix = Number(j.now_unix || Math.floor(Date.now() / 1000));
    let onlineN = 0;
    ids.forEach((id) => {
      const w = workers[id] || {};
      const live = w.live || {};
      const pruned = w.coordinator_pruned === true;
      const localOnly = w.local_pool_worker === true;
      // Trust coordinator Online (PoH activity). Fuzz-only heartbeats refresh
      // last_seen but must not paint as live pool miners.
      const online = !pruned && (localOnly || !!w.online || !!(live.online));
      if (online) onlineN++;
      const ranges = Number(w.accepted_ranges ?? w.ranges ?? 0);
      const attempts = Number(w.accepted_attempts ?? w.attempts ?? 0);
      const payout = Number(w.payout_hmc ?? w.payout ?? 0);
      const gh = Number(w.hashrate_gh_s || live.hashrate_gh_s || 0);
      const seen = Number(w.last_seen_unix || live.last_seen_unix || 0);
      const fuzzSeen = Number(w.last_fuzz_seen_unix || live.last_fuzz_seen_unix || 0);
      const pohSeen = Number(w.last_poh_seen_unix || live.last_poh_seen_unix || 0);
      // Fuzz-only heartbeats can refresh last_seen without PoH work. Keep the
      // row, but do not call it a live pool miner.
      const fuzzOnly = !online && fuzzSeen > 0 && (!(pohSeen > 0) || fuzzSeen >= pohSeen);
      const statusLbl = online ? 'live' : (fuzzOnly ? 'offline · fuzz-only' : 'offline');
      const age = seen > 0 ? Math.max(0, sampleUnix - seen) : -1;
      const tr = document.createElement('tr');
      const nameSuffix = pruned ? ' <span class="muted">(mirror)</span>' : (localOnly ? ' <span class="muted">(local)</span>' : (fuzzOnly ? ' <span class="muted">(fuzz-only)</span>' : ''));
      tr.innerHTML =
        '<td class="' + (online ? 'worker-online' : 'worker-off') + '" title="' + statusLbl + '">' + (online ? '●' : '○') + '</td>' +
        '<td class="mono">' + esc(id) + nameSuffix + '</td>' +
        '<td class="' + (online ? 'worker-online' : 'worker-off') + '">' + statusLbl + '</td>' +
        '<td class="mono">' + esc(online && gh > 0 ? fmtGh(gh) : '—') + '</td>' +
        '<td class="mono muted">' + esc(age >= 0 ? (fmtDurShort(age) + ' ago') : '—') + '</td>' +
        '<td class="mono">' + String(ranges) + '</td>' +
        '<td class="mono">' + String(attempts) + '</td>' +
        '<td class="mono">' + payout.toFixed(6) + '</td>';
      tb.appendChild(tr);
    });
    if (note) {
      const liveN = Number(j.workers_online != null ? j.workers_online : (j.miners != null ? j.miners : onlineN));
      const trackedN = Number(j.workers_count || ids.length);
      const heading = $('workers-heading');
      if (heading) {
        heading.textContent = 'Coordinator workers · ' + liveN + ' live · ' + trackedN + ' tracked IDs';
      }
      const stale = j.stale === true ? (' · stale ' + Number(j.stale_sec || 0) + 's') : '';
      const desk = String(j.desktop_worker_id || '').trim();
      const injected = j.desktop_worker_injected === true;
      let extra = '';
      if (injected && desk) extra = ' · ' + desk + ' shown from local mirror (re-start pool worker to re-register on coordinator)';
      note.textContent = 'Pool miners: ' + liveN + ' · tracked IDs ' + trackedN + ' · pool attempts ' + String(j.accepted_attempts || 0) + stale + extra;
    }
  } catch (e) {
    tb.innerHTML = '<tr><td colspan="8" class="muted">' + esc(String(e.message || 'unavailable')) + '</td></tr>';
    const headingFail = $('workers-heading');
    if (headingFail) headingFail.textContent = 'Coordinator workers';
    if (note) note.textContent = 'Coordinator workers unavailable — check pool API path (/pool/api on hackme.tech).';
  }
}

const BLOCKS_PAGE = 50;
/** Lowest block index currently in the table (next "Load older" asks for index < this). */
let blocksOldestShown = null;
/** True after Load older / Go to: 5s auto-poll stops overwriting the table. */
let blocksBrowsing = false;

function setBlocksPageNote(msg) {
  const el = $('blocks-page-note');
  if (!el) return;
  el.style.display = msg ? 'block' : 'none';
  el.textContent = msg || '';
}

function syncOlderButton() {
  const btn = $('btn-blocks-older');
  if (!btn) return;
  const done = blocksOldestShown !== null && blocksOldestShown <= 0;
  btn.disabled = done;
  btn.textContent = done ? 'Genesis reached' : 'Load older';
}

// Appends rows with index < before. Returns false when nothing older came back.
async function appendBlocksBefore(before) {
  const tb = $('blocks-body');
  if (!tb) return false;
  const r = await fetchJsonTimeout(apiUrl('/reports/blocks?limit=' + BLOCKS_PAGE + '&source=auto&before=' + before), 6000);
  if (!r.ok) {
    setBlocksPageNote('failed to load older blocks');
    return false;
  }
  const j = await r.json();
  // Peers without before= support return the tip again: keep only strictly older rows.
  const rows = (j.blocks || []).filter((b) => Number(b.index) < before);
  if (!rows.length) {
    if ((j.blocks || []).length) setBlocksPageNote('Block source does not support paging yet (older node/hub).');
    return false;
  }
  rows.forEach((b) => tb.appendChild(blockRow(b)));
  blocksOldestShown = Number(rows[rows.length - 1].index);
  return true;
}

async function loadOlderBlocks() {
  if (blocksOldestShown === null || blocksOldestShown <= 0) return;
  blocksBrowsing = true;
  setBlocksPageNote('');
  await appendBlocksBefore(blocksOldestShown);
  syncOlderButton();
}

async function gotoBlock() {
  const v = String($('in-blocks-goto').value || '').trim();
  if (!/^\d+$/.test(v)) return;
  const tb = $('blocks-body');
  if (!tb) return;
  blocksBrowsing = true;
  tb.innerHTML = '';
  setBlocksPageNote('');
  blocksOldestShown = null;
  if (!(await appendBlocksBefore(Number(v) + 1))) {
    tb.innerHTML = '<tr><td colspan="5" class="muted">no blocks at or below #' + esc(v) + '</td></tr>';
  }
  syncOlderButton();
}

function blockRow(b) {
  const hashFull = blockHashFull(b) || String(b.hash_prefix || '').trim();
  const tr = document.createElement('tr');
  tr.className = 'clickable';
  tr.title = 'Click hash to copy full block hash · click row to load task id';
  tr.addEventListener('click', (ev) => {
    if (ev.target && ev.target.closest && ev.target.closest('[data-copy-hash]')) {
      ev.preventDefault();
      copyText(hashFull);
      return;
    }
    const v = String(b.task_id || '').trim();
    if (v) {
      $('in-tx').value = v;
    }
  });
  tr.innerHTML =
    '<td class="mono">' + String(b.index || 0) + '</td>' +
    '<td class="mono">' + fmtTs(b.timestamp_unix) + '</td>' +
    '<td>' + esc(String(b.task_kind || '—')) + '</td>' +
    '<td class="mono">' + esc(short(b.task_id || '—', 20)) + '</td>' +
    '<td class="mono" data-copy-hash="1" title="' + esc(hashFull || '—') + '">' + esc(short(hashFull || '—', 18)) + '</td>';
  return tr;
}

async function refreshBlocks() {
  const noteEl = $('blocks-sync-note');
  const r = await fetchJsonTimeout(apiUrl('/reports/blocks?limit=20&source=auto'), 6000);
  const tb = $('blocks-body');
  if (!tb) return;
  tb.innerHTML = '';
  blocksOldestShown = null;
  setBlocksPageNote('');
  syncOlderButton();
  if (!r.ok) {
    tb.innerHTML = '<tr><td colspan="5" class="muted">failed to load</td></tr>';
    return;
  }
  const j = await r.json();
  const src = String(j.blocks_source || 'local_ledger');
  if (noteEl) {
    if (src === 'canonical_peer') {
      noteEl.style.display = 'block';
      noteEl.textContent = String(j.note || 'Block list proxied from canonical command node.').trim();
    } else if (explorerBlocksSyncNote) {
      noteEl.style.display = 'block';
      noteEl.textContent = explorerBlocksSyncNote;
    } else {
      noteEl.style.display = 'none';
      noteEl.textContent = '';
    }
  }
  const rows = j.blocks || [];
  if (!rows.length) {
    tb.innerHTML = '<tr><td colspan="5" class="muted">no blocks</td></tr>';
    return;
  }
  rows.forEach((b) => tb.appendChild(blockRow(b)));
  blocksOldestShown = Number(rows[rows.length - 1].index);
  syncOlderButton();
}

async function refreshTxPool() {
  const r = await fetchJsonTimeout(apiUrl('/tx/pool'), 5000);
  const tb = $('tx-body');
  if (!tb) return;
  tb.innerHTML = '';
  if (!r.ok) {
    tb.innerHTML = '<tr><td colspan="5" class="muted">failed to load</td></tr>';
    return;
  }
  const j = await r.json();
  const rows = j.txs || [];
  if (!rows.length) {
    tb.innerHTML = '<tr><td colspan="5" class="muted">no pending tx</td></tr>';
    return;
  }
  rows.slice(0, 50).forEach((tx) => {
    const tr = document.createElement('tr');
    tr.className = 'clickable';
    tr.title = 'Click to inspect sender/receiver';
    tr.addEventListener('click', () => {
      const from = String(tx.from || '').trim();
      const to = String(tx.to || '').trim();
      const pick = from || to;
      if (pick) {
        $('in-addr').value = pick;
        void findAddr();
      }
    });
    tr.innerHTML =
      '<td>' + esc(String(tx.status || 'pending')) + '</td>' +
      '<td class="mono">' + esc(short(tx.from || '—', 14)) + '</td>' +
      '<td class="mono">' + esc(short(tx.to || '—', 14)) + '</td>' +
      '<td class="mono">' + hmc(tx.amount_units) + '</td>' +
      '<td class="mono">' + String(tx.nonce || 0) + '</td>';
    tb.appendChild(tr);
  });
}

async function findTx() {
  const query = String($('in-tx').value || '').trim();
  if (!query) return;
  const out = $('tx-result');
  out.innerHTML = '<span class="muted">loading...</span>';

  // 1) First try strict TX lookup (tx hashes are alphanumeric; public nginx 403s anything else).
  try {
    if (!/^[A-Za-z0-9]+$/.test(query)) throw new Error('not a tx hash');
    const txR = await fetch(apiUrl('/tx/' + encodeURIComponent(query)), { cache: 'no-store' });
    if (txR.ok) {
      const tx = await txR.json();
      const recipient = String(tx.to || '').trim();
      out.innerHTML = renderLookupCard('Transaction match', [
        { key: 'Lookup type', value: 'tx_hash' },
        { key: 'Query', value: query },
        { key: 'Status', value: String(tx.status || 'unknown') },
        { key: 'TX hash', value: String(tx.tx_hash || query), highlight: true },
        { key: 'Recipient wallet', value: isPublicWallet(recipient) ? recipient : 'not available' }, // transfer: only public HMC- shown
        { key: 'Included in block', value: String(tx.block_index || 'pending') },
      ]);
      return;
    }
  } catch (_) {}

  // 2) Whole-chain lookup on the node (indexed: task id, block hash/prefix, block index).
  //    Older nodes ignore ?q= and return recent rows (no "lookup" key) → fall back to the scan below.
  let serverHit = null;
  let serverAnswered = false;
  try {
    const lr = await fetch(apiUrl('/reports/blocks?q=' + encodeURIComponent(query)), { cache: 'no-store' });
    if (lr.ok) {
      const lj = await lr.json();
      if (lj && lj.lookup === true) {
        serverAnswered = true;
        if (lj.found && Array.isArray(lj.blocks) && lj.blocks.length) serverHit = lj.blocks[0];
      }
    }
  } catch (_) {}

  // 3) Fallback: search recent blocks by task_id or full/prefix hash.
  //    A follower lookup can answer "not found" from an empty local ledger while the
  //    recent-block table is already showing canonical rows. Scan those rows too.
  try {
    let rows = [];
    if (serverHit) {
      rows = [serverHit];
    } else {
      const blocksR = await fetch(apiUrl('/reports/blocks?limit=400&source=auto'), { cache: 'no-store' });
      if (blocksR.ok) rows = (await blocksR.json()).blocks || [];
    }
    {
      const q = query.toLowerCase();
      const hit = serverHit || rows.find((b) => {
        const taskId = String(b.task_id || '').toLowerCase();
        const hashFull = String(b.hash || '').toLowerCase();
        const hashPrefix = String(b.hash_prefix || '').toLowerCase().replace(/…$/, '').replace(/\.\.\.$/, '');
        return taskId === q || taskId.includes(q) ||
          (hashFull && (hashFull === q || hashFull.startsWith(q) || hashFull.includes(q))) ||
          hashPrefix.startsWith(q) || hashPrefix.includes(q);
      });
      if (hit) {
        let minerWallet = String(hit.miner_address || '').trim();
        if (!minerWallet) {
          try {
            const br = await fetch(apiUrl('/reports/block?index=' + encodeURIComponent(String(hit.index))), { cache: 'no-store' });
            if (br.ok) {
              const one = await br.json();
              minerWallet = String(one.miner_address || '').trim();
            }
          } catch (_) {}
        }
        if (!minerWallet) {
          try {
            const chainR = await fetch(apiUrl('/chain?limit=500'), { cache: 'no-store' });
            if (chainR.ok) {
              const cj = await chainR.json();
              const blocks = cj.blocks || [];
              const want = Number(hit.index);
              const full = blocks.find((b) => Number(b.index) === want);
              minerWallet = String((full && (full.miner_address_effective || full.miner_address)) || '').trim();
            }
          } catch (_) {}
        }
        out.innerHTML = renderLookupCard('Block / task match', [
          { key: 'Lookup type', value: 'block_task_or_hash' },
          { key: 'Query', value: query },
          { key: 'Block index', value: String(hit.index || 0), highlight: true },
          { key: 'Task kind', value: String(hit.task_kind || '—') },
          { key: 'Task ID', value: String(hit.task_id || '—') },
          { key: 'Block hash', value: String(hit.hash || hit.hash_prefix || '—'), highlight: true },
          { key: 'Timestamp', value: fmtTs(hit.timestamp_unix) },
          { key: 'Miner / reward address', value: displayMinerFromBlock(minerWallet) },
          { key: 'Note', value: 'On-chain mint credits this miner address + node wallet row; another HMC- label with balance 0 simply never received mints/transfers.' },
        ]);
        return;
      }
    }
  } catch (_) {}

  out.innerHTML = '<span class="muted">Not found: no tx hash, block index, block hash/prefix (≥8 hex) or task id matches.</span>';
}

function fmtHmcUnits(units) {
  const n = Number(units || 0);
  if (!Number.isFinite(n)) return '0.00000000';
  return (n / 1e8).toLocaleString(undefined, { minimumFractionDigits: 8, maximumFractionDigits: 8 });
}
function fmtUnitsInt(units) {
  const n = Math.trunc(Number(units || 0));
  if (!Number.isFinite(n)) return '0';
  return n.toLocaleString(undefined);
}
function renderAddrState(j) {
  const addr = String(j.address || $('in-addr').value || '—');
  const units = Number(j.balance_units || 0);
  const hmc = Number.isFinite(Number(j.balance_hmc)) ? Number(j.balance_hmc) : (units / 1e8);
  const hmcTxt = Number.isFinite(hmc)
    ? hmc.toLocaleString(undefined, { minimumFractionDigits: 8, maximumFractionDigits: 8 })
    : fmtHmcUnits(units);
  const nonce = Number(j.next_nonce || 0);
  const source = String(j.source || '—');
  const form = String(j.address_form || '');
  const formLabel = form === 'long' ? 'long (HMC- + 64 hex)' : (form === 'legacy' ? 'legacy (HMC- + 16 hex)' : '—');
  const raw = Object.assign({}, j, { balance_hmc_estimate: (units / 1e8).toFixed(8) });
  let related = '';
  const relAddr = String(j.related_legacy_address || '').trim();
  const relNote = String(j.related_note || '').trim();
  if (relAddr || relNote) {
    const relUnits = Number(j.related_legacy_balance_units || 0);
    const relHmc = Number.isFinite(Number(j.related_legacy_balance_hmc))
      ? Number(j.related_legacy_balance_hmc)
      : (relUnits / 1e8);
    const relHmcTxt = Number.isFinite(relHmc)
      ? relHmc.toLocaleString(undefined, { minimumFractionDigits: 8, maximumFractionDigits: 8 })
      : fmtHmcUnits(relUnits);
    related = '<div class="result-card" style="margin-top:0.75rem;border-color:rgba(0,255,136,0.25)">' +
      '<div class="result-title">Same key · related form</div>' +
      '<div class="result-grid">' +
        (relAddr
          ? ('<div class="result-key">Legacy address</div><div class="result-val mono"><a href="?addr=' + encodeURIComponent(relAddr) + '">' + esc(relAddr) + '</a></div>' +
             '<div class="result-key">Legacy balance</div><div class="result-val result-highlight mono">' + esc(relHmcTxt) + ' HMC</div>' +
             '<div class="result-key">Legacy nonce</div><div class="result-val mono">' + esc(String(j.related_legacy_next_nonce || 0)) + '</div>' +
             '<div class="result-key">Legacy source</div><div class="result-val mono">' + esc(String(j.related_legacy_source || '—')) + '</div>')
          : '') +
        (relNote ? ('<div class="result-key">Note</div><div class="result-val">' + esc(relNote) + '</div>') : '') +
      '</div></div>';
  }
  return '' +
    '<div class="addr-pill"><span class="live-dot" style="animation:none;opacity:0.85"></span><span class="mono">' + esc(addr) + '</span></div>' +
    '<div class="addr-balance">' +
      '<span class="amt">' + esc(hmcTxt) + '</span>' +
      '<span class="unit">HMC</span>' +
      '<span class="sub mono">units ' + esc(fmtUnitsInt(units)) + ' · next nonce ' + esc(String(nonce)) + (form ? (' · ' + esc(formLabel)) : '') + '</span>' +
    '</div>' +
    '<div class="result-card">' +
      '<div class="result-title">Account</div>' +
      '<div class="result-grid">' +
        '<div class="result-key">Balance</div><div class="result-val result-highlight mono">' + esc(hmcTxt) + ' HMC</div>' +
        '<div class="result-key">Balance units</div><div class="result-val mono">' + esc(fmtUnitsInt(units)) + '</div>' +
        '<div class="result-key">Next nonce</div><div class="result-val mono">' + esc(String(nonce)) + '</div>' +
        '<div class="result-key">Form</div><div class="result-val mono">' + esc(formLabel) + '</div>' +
        '<div class="result-key">Source</div><div class="result-val mono">' + esc(source) + '</div>' +
      '</div>' +
    '</div>' +
    related +
    '<div class="addr-raw"><details><summary>Raw JSON</summary><pre class="mono">' + esc(JSON.stringify(raw, null, 2)) + '</pre></details></div>';
}
async function findAddr() {
  const addr = String($('in-addr').value || '').trim();
  if (!addr) return;
  const out = $('addr-result');
  out.textContent = 'loading…';
  const r = await fetch(apiUrl('/address/' + encodeURIComponent(addr)), { cache: 'no-store' });
  if (!r.ok) {
    out.textContent = 'not found';
    return;
  }
  const j = await r.json();
  out.innerHTML = renderAddrState(j);
}

$('btn-refresh-blocks').addEventListener('click', () => { blocksBrowsing = false; void refreshBlocks(); });
$('btn-blocks-older').addEventListener('click', loadOlderBlocks);
$('btn-blocks-goto').addEventListener('click', gotoBlock);
$('in-blocks-goto').addEventListener('keydown', (ev) => { if (ev.key === 'Enter') gotoBlock(); });
$('btn-refresh-tx').addEventListener('click', refreshTxPool);
const btnWk = $('btn-refresh-workers');
if (btnWk) btnWk.addEventListener('click', refreshWorkers);
$('btn-find-tx').addEventListener('click', findTx);
$('btn-find-addr').addEventListener('click', findAddr);
$('in-tx').addEventListener('keydown', (ev) => {
  if (ev.key === 'Enter') {
    ev.preventDefault();
    findTx();
  }
});
$('in-addr').addEventListener('keydown', (ev) => {
  if (ev.key === 'Enter') {
    ev.preventDefault();
    findAddr();
  }
});
async function refreshAll() {
  if (pollInFlight) return;
  pollInFlight = true;
  try {
    // While browsing history (Load older / Go to), keep the table; Refresh returns to tip.
    await Promise.all([refreshTop(), blocksBrowsing ? null : refreshBlocks(), refreshTxPool(), refreshWorkers()]);
  } finally {
    pollInFlight = false;
  }
}

setInterval(() => { void refreshAll(); }, 5000);
void refreshAll();

(function bootAddrQuery() {
  try {
    const sp = new URLSearchParams(location.search || '');
    const addr = String(sp.get('addr') || sp.get('address') || '').trim();
    if (!addr) return;
    const inp = $('in-addr');
    if (inp) inp.value = addr;
    void findAddr();
  } catch (_) {}
})();

(function wireExplorerNav() {
  const host = String(location.hostname || '').toLowerCase();
  const onPublic = host === 'hackme.tech' || host === 'www.hackme.tech';
  const dash = document.querySelector('[data-nav="dashboard"]');
  const site = document.querySelector('[data-nav="site"]');
  const exp = document.querySelector('[data-nav="explorer"]');
  if (onPublic) {
    if (site) site.href = 'https://hackme.tech/';
    if (dash) dash.href = 'https://hackme.tech/#downloads';
    if (exp) exp.href = '/pool/explorer';
  } else {
    if (site) site.href = 'https://hackme.tech/';
    if (dash) dash.href = '/';
    if (exp) exp.href = '/explorer';
  }
})();

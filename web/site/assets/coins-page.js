(() => {
  const POOL_STATS = "/pool/coordinator/api/pool/stats";
  const WORK_STATS = "/pool/coordinator/api/work/stats";

  function esc(s) {
    return String(s ?? "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
  }

  function statusClass(st) {
    if (st === "live" || st === "accrual") return "live";
    if (st === "prelaunch") return "prelaunch";
    return "planned";
  }

  function iconHtml(coin) {
    if (coin.iconType === "image" && coin.icon) {
      const cls =
        coin.id === "sup" ? "sup" : coin.id === "hmc" ? "live" : coin.id === "hms" ? "hms" : "planned";
      return `<div class="coin-icon ${cls}"><img src="${esc(coin.icon)}" alt="${esc(coin.symbol)}" width="52" height="52" /></div>`;
    }
    const accent = coin.accent || "planned";
    return `<div class="coin-icon planned" style="--coin-glow:#fbbf24">${esc(coin.iconLetter || coin.symbol)}</div>`;
  }

  function renderCard(coin) {
    const st = statusClass(coin.status);
    const highlights =
      Array.isArray(coin.highlights) && coin.highlights.length
        ? `<ul class="coin-highlights">${coin.highlights.map((h) => `<li>${esc(h)}</li>`).join("")}</ul>`
        : "";
    const links = coin.links
      ? Object.entries(coin.links)
          .map(([k, url]) => `<a href="${esc(url)}" target="_blank" rel="noreferrer">${esc(k)}</a>`)
          .join("")
      : "";
    return `
      <article class="coin-card glass" data-coin-id="${esc(coin.id)}" style="--coin-glow:${coin.id === "sup" ? "#a855f7" : coin.id === "hms" ? "#34d399" : "#4de4ff"}">
        <div class="coin-card-head">
          ${iconHtml(coin)}
          <div>
            <span class="coin-status ${st}">${esc(coin.status)}</span>
            <h3>${esc(coin.name)} <span class="muted">(${esc(coin.symbol)})</span></h3>
          </div>
        </div>
        <p class="coin-tagline">${esc(coin.tagline)}</p>
        <ul class="coin-meta-list">
          <li><strong>Algorithm</strong> ${esc(coin.algorithm)}</li>
          <li><strong>Listing</strong> ${esc(coin.listing)}</li>
          <li><strong>Earn</strong> ${esc(coin.earn)}</li>
          <li><strong>Trade</strong> ${esc(coin.trade)}</li>
        </ul>
        ${highlights}
        ${links ? `<div class="coin-links">${links}</div>` : ""}
      </article>`;
  }

  async function fetchJson(url) {
    try {
      const r = await fetch(url, { cache: "no-store" });
      if (!r.ok) return null;
      return await r.json();
    } catch (_) {
      return null;
    }
  }

  /** Same delivered GH/s headline as homepage hero / ticker. */
  function deliveredPoolGHS(stats) {
    if (!stats || typeof stats !== "object") return NaN;
    const delivered = Number(stats.pool_hashrate_gh_s_delivered);
    if (Number.isFinite(delivered) && delivered > 0) return delivered;
    const kind = String(stats.pool_hashrate_kind || "");
    if (kind === "delivered_verified_shares_10m") {
      const gh = Number(stats.pool_hashrate_gh_s);
      if (Number.isFinite(gh) && gh > 0) return gh;
    }
    return NaN;
  }

  function fmtPoolGHS(gh) {
    const n = Number(gh);
    if (!Number.isFinite(n) || n <= 0) return "—";
    if (n >= 1000) return `${(n / 1000).toFixed(2)} TH/s`;
    const ghStr = n < 0.01 ? n.toFixed(4) : n < 1 ? n.toFixed(2) : n.toFixed(1);
    return `${ghStr} GH/s`;
  }

  function sharedGHS() {
    return typeof window !== "undefined" ? window.HackMeDeliveredGHS : null;
  }

  function paintFromSnapshot(work, pool) {
    const el = document.getElementById("coins-live-stats");
    if (!el) return;
    const shared = sharedGHS();
    const delivered = shared && typeof shared.deliveredPoolGHS === "function"
      ? shared.deliveredPoolGHS
      : deliveredPoolGHS;
    const fmt = shared && typeof shared.fmtPoolGHS === "function" ? shared.fmtPoolGHS : fmtPoolGHS;
    const miners =
      (work && (work.workers_online ?? work.miners)) ??
      (pool && (pool.miners ?? pool.workers));
    const ghWork = delivered(work);
    const gh = Number.isFinite(ghWork) ? ghWork : NaN;
    el.innerHTML = `
      <span class="pill">Pool miners: <strong>${esc(miners ?? "—")}</strong></span>
      <span class="pill">Pool hashrate: <strong>${esc(fmt(gh))}</strong></span>
      <span class="pill">HMC settlement: live on hackme.tech</span>`;
  }

  async function paintLiveStats() {
    const shared = sharedGHS();
    const work = shared
      ? shared.getWork() || (await shared.refresh())
      : await fetchJson(WORK_STATS);
    const pool = await fetchJson(POOL_STATS);
    paintFromSnapshot(work, pool);
  }

  async function init() {
    const grid = document.getElementById("coins-grid");
    if (!grid) return;
    let data;
    try {
      const r = await fetch("./assets/ecosystem-coins.json", { cache: "no-store" });
      data = await r.json();
    } catch (_) {
      grid.innerHTML = "<p class=\"muted\">Could not load coin registry.</p>";
      return;
    }
    const coins = data.coins || [];
    const sup = coins.find((c) => c.id === "sup");
    const rest = coins.filter((c) => c.id !== "sup");
    const order = sup ? [sup, ...rest.filter((c) => c.id === "hmc"), ...rest.filter((c) => c.id !== "hmc" && c.id !== "sup")] : coins;
    grid.innerHTML = order.map(renderCard).join("");
    const shared = sharedGHS();
    if (shared && typeof shared.subscribe === "function") {
      shared.subscribe((work) => {
        void fetchJson(POOL_STATS).then((pool) => paintFromSnapshot(work, pool));
      });
      void paintLiveStats();
    } else {
      void paintLiveStats();
      setInterval(paintLiveStats, 12000);
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", init);
  } else {
    init();
  }
})();

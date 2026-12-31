/**
 * One coordinator work/stats poller for public delivered GH/s.
 * Homepage ticker, hero/table, and coins.html read the same snapshot and 1-decimal format.
 */
(() => {
  const CACHE = "20270101ghs";
  const WORK_URL = "/pool/coordinator/api/work/stats";
  const POLL_MS = 12000;

  let work = null;
  let fetchedAt = 0;
  let inflight = null;
  let timer = null;
  const listeners = new Set();

  /** Fail closed per request: a thrown fetch must not reject sibling callers. */
  async function fetchStats(url) {
    try {
      const res = await fetch(url, { cache: "no-store" });
      if (!res.ok) return null;
      const data = await res.json();
      if (!data || data.status === "error") return null;
      return data;
    } catch (_) {
      return null;
    }
  }

  function deliveredPoolGHS(stats) {
    if (!stats || typeof stats !== "object") return NaN;
    const delivered = Number(stats.pool_hashrate_gh_s_delivered);
    if (Number.isFinite(delivered) && delivered > 0) return delivered;
    const kind = String(stats.pool_hashrate_kind || "");
    if (kind === "delivered_verified_shares_10m") {
      const gh = Number(stats.pool_hashrate_gh_s);
      if (Number.isFinite(gh) && gh > 0) return gh;
      const hs = Number(stats.hashrate);
      if (Number.isFinite(hs) && hs > 0) return hs / 1e9;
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

  function headline(stats) {
    return fmtPoolGHS(deliveredPoolGHS(stats == null ? work : stats));
  }

  function notify() {
    listeners.forEach((fn) => {
      try {
        fn(work);
      } catch (_) {}
    });
  }

  async function refresh() {
    if (inflight) return inflight;
    inflight = (async () => {
      try {
        const data = await fetchStats(WORK_URL);
        if (data) {
          work = data;
          fetchedAt = Date.now();
          notify();
        }
        return work;
      } finally {
        inflight = null;
      }
    })();
    return inflight;
  }

  function getWork() {
    // Do not hand out a snapshot as current without a refresh attempt.
    if (work && fetchedAt && Date.now() - fetchedAt > POLL_MS) {
      void refresh();
    }
    return work;
  }

  function getDelivered() {
    return deliveredPoolGHS(work);
  }

  function getFetchedAt() {
    return fetchedAt;
  }

  function subscribe(fn) {
    if (typeof fn !== "function") return () => {};
    listeners.add(fn);
    if (work) {
      try {
        fn(work);
      } catch (_) {}
    }
    return () => listeners.delete(fn);
  }

  function start() {
    if (timer) return;
    void refresh();
    timer = setInterval(() => {
      if (typeof document !== "undefined" && document.hidden) return;
      void refresh();
    }, POLL_MS);
  }

  const api = {
    CACHE,
    WORK_URL,
    POLL_MS,
    fetchStats,
    deliveredPoolGHS,
    fmtPoolGHS,
    headline,
    refresh,
    getWork,
    getDelivered,
    getFetchedAt,
    subscribe,
    start,
  };

  if (typeof window !== "undefined") {
    window.HackMeDeliveredGHS = api;
    if (typeof document !== "undefined") {
      if (document.readyState === "loading") {
        document.addEventListener("DOMContentLoaded", start);
      } else {
        start();
      }
    } else {
      start();
    }
  }

  if (typeof module !== "undefined" && module.exports) {
    module.exports = api;
  }
})();

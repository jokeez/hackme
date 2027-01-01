(() => {
  /** Published installer channel label (UI / news). Artifact URLs use PUBLISHED_ARTIFACT_VER. */
  const RELEASE_VER = "0.1.1";
  /** Published downloadables on GitHub / dist (installer channel). */
  const PUBLISHED_ARTIFACT_VER = "0.1.1";
  /** HackMe OS ISO channel follows PUBLISHED_ARTIFACT_VER. */
  const ISO_CHANNEL = PUBLISHED_ARTIFACT_VER;

  /** Sub-1 TH/s → GH/s (matches dashboard / explorer pool strip). */
  function fmtPoolHashrateTHS(ths, mock) {
    const th = Number(ths);
    if (!Number.isFinite(th) || th <= 0) return "—";
    const star = mock ? " *" : "";
    if (th < 1) {
      const gh = th * 1000;
      const ghStr = gh < 0.01 ? gh.toFixed(4) : gh < 1 ? gh.toFixed(2) : gh.toFixed(1);
      return `${ghStr} GH/s${star}`;
    }
    const thStr = th < 1 ? th.toFixed(3) : th.toFixed(2);
    return `${thStr} TH/s${star}`;
  }

  const COMMUNITY = {
    github: "https://github.com/jokeez/hackme",
    annMd: "https://bitcointalk.org/index.php?topic=5583373.0",
    x: "https://x.com/Hackme_tech",
    facebook: "https://www.facebook.com/profile.php?id=61593651155616",
    reddit: "https://www.reddit.com/user/Hackme-Official/",
    discord: "https://discord.gg/QMxSeaTSrQ",
    tgChannel: "https://t.me/hackme_tech",
    tgEn: "https://t.me/hackme_en",
    tgRu: "https://t.me/hackme_ru",
  };

  const CONFIG = {
    explorerUrl: "/explorer-lite.html",
    newsUrl: "/news.html",
    newsFeed: "/assets/news-feed.json",
    newsDisplayIndex: "/assets/news-display-index.json",
    newsDisplay: "/assets/news-display.json",
    newsArchive: "/assets/news.json",
    releaseChannel: RELEASE_VER,
    releaseChannelNote: RELEASE_VER + " published installer channel — Economics v2 at block 550,000 (≈ Nov 15) · longer wallets · miner/Orders packages (deb/rpm/Arch/Docker) · Dig/Hunt · soft-launch Exchange desk; installers " + PUBLISHED_ARTIFACT_VER + ". This is not a product-stable declaration.",
    publishedArtifactVer: PUBLISHED_ARTIFACT_VER,
    releaseBase: `/dist/release_${PUBLISHED_ARTIFACT_VER}`,
    // Primary downloads: DNS-only dl.hackme.tech. Apex /dist and GitHub stay as the same bytes.
    // Cloudflare can stall large or small bodies on some networks; the direct host does not.
    directRelease: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}`,
    ghRelease: `https://github.com/jokeez/hackme/releases/download/${PUBLISHED_ARTIFACT_VER}`,
    windowsInstaller: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/HackMe-Setup-${PUBLISHED_ARTIFACT_VER}.exe`,
    windowsInstallerGh: `https://github.com/jokeez/hackme/releases/download/${PUBLISHED_ARTIFACT_VER}/HackMe-Setup-${PUBLISHED_ARTIFACT_VER}.exe`,
    windowsInstallerMirror: `/dist/release_${PUBLISHED_ARTIFACT_VER}/HackMe-Setup-${PUBLISHED_ARTIFACT_VER}.exe?v=20260724`,
    windowsBundle: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme_${PUBLISHED_ARTIFACT_VER}_windows.zip`,
    windowsBundleGh: `https://github.com/jokeez/hackme/releases/download/${PUBLISHED_ARTIFACT_VER}/hackme_${PUBLISHED_ARTIFACT_VER}_windows.zip`,
    windowsBundleMirror: `/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme_${PUBLISHED_ARTIFACT_VER}_windows.zip`,
    windowsBundleLegacy: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme_${PUBLISHED_ARTIFACT_VER}_windows.zip`,
    windowsBundleLegacyMirror: `/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme_${PUBLISHED_ARTIFACT_VER}_windows.zip`,
    linuxBundle: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme_${PUBLISHED_ARTIFACT_VER}_linux.tar.gz`,
    linuxBundleGh: `https://github.com/jokeez/hackme/releases/download/${PUBLISHED_ARTIFACT_VER}/hackme_${PUBLISHED_ARTIFACT_VER}_linux.tar.gz`,
    linuxBundleMirror: `/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme_${PUBLISHED_ARTIFACT_VER}_linux.tar.gz`,
    linuxDeb: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-node_${PUBLISHED_ARTIFACT_VER}_amd64.deb`,
    linuxDebMirror: `/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-node_${PUBLISHED_ARTIFACT_VER}_amd64.deb`,
    linuxRpm: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-node-${PUBLISHED_ARTIFACT_VER}.x86_64.rpm`,
    linuxRpmMirror: `/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-node-${PUBLISHED_ARTIFACT_VER}.x86_64.rpm`,
    linuxArch: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-node-${PUBLISHED_ARTIFACT_VER}-x86_64.pkg.tar.zst`,
    linuxArchMirror: `/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-node-${PUBLISHED_ARTIFACT_VER}-x86_64.pkg.tar.zst`,
    hackmeOSIso: `https://dl.hackme.tech/dist/release_${ISO_CHANNEL}/HackMe-OS-${ISO_CHANNEL}-amd64.iso`,
    hackmeOSIsoGh: `https://github.com/jokeez/hackme/releases/download/${ISO_CHANNEL}/HackMe-OS-${ISO_CHANNEL}-amd64.iso`,
    hackmeOSIsoMirror: `/dist/release_${ISO_CHANNEL}/HackMe-OS-${ISO_CHANNEL}-amd64.iso`,
    hackmeOSIsoLegacy: `/dist/release_${ISO_CHANNEL}/HackMe-Miner-${ISO_CHANNEL}-amd64.iso`,
    hackmeOSSha: `https://dl.hackme.tech/dist/release_${ISO_CHANNEL}/SHA256SUMS-iso.txt`,
    hackmeOSShaGh: `https://github.com/jokeez/hackme/releases/download/${ISO_CHANNEL}/SHA256SUMS-iso.txt`,
    hackmeOSShaMirror: `/dist/release_${ISO_CHANNEL}/SHA256SUMS-iso.txt`,
    isoChannel: ISO_CHANNEL,
    fuzzingLinux: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-fuzzing-${PUBLISHED_ARTIFACT_VER}-linux-amd64`,
    fuzzingWindows: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-fuzzing-${PUBLISHED_ARTIFACT_VER}-windows-amd64.exe`,
    fuzzingBuildLinux: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-fuzzing-build-${PUBLISHED_ARTIFACT_VER}-linux-amd64`,
    fuzzingBuildWindows: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/hackme-fuzzing-build-${PUBLISHED_ARTIFACT_VER}-windows-amd64.exe`,
    shaSums: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/SHA256SUMS.txt`,
    shaSumsGh: `https://github.com/jokeez/hackme/releases/download/${PUBLISHED_ARTIFACT_VER}/SHA256SUMS.txt`,
    shaSumsMirror: `/dist/release_${PUBLISHED_ARTIFACT_VER}/SHA256SUMS.txt`,
    latestJson: `https://dl.hackme.tech/dist/latest.json`,
    latestJsonGh: `https://github.com/jokeez/hackme/releases/latest/download/latest.json`,
    manifest: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/RELEASE_MANIFEST.json`,
    buildInfo: `https://dl.hackme.tech/dist/release_${PUBLISHED_ARTIFACT_VER}/BUILD_INFO.txt`,
  };

  function setHref(id, href) {
    const el = document.getElementById(id);
    if (!el || !href) return;
    el.href = href;
  }

  function wireExplorerLinks() {
    setHref("explorer-link-top", CONFIG.explorerUrl);
    setHref("explorer-link-hero", CONFIG.explorerUrl);
    setHref("explorer-link-card", CONFIG.explorerUrl);
  }

  function ensureNewsLink(selector) {
    const container = document.querySelector(selector);
    if (!container) return;
    const exists = Array.from(container.querySelectorAll("a")).some((a) => {
      const href = (a.getAttribute("href") || "").trim().toLowerCase();
      return href.endsWith("/news.html") || href === "./news.html" || href === "news.html";
    });
    if (exists) return;
    const link = document.createElement("a");
    link.href = CONFIG.newsUrl;
    link.textContent = "News";
    container.appendChild(link);
  }

  function wireNewsLinks() {
    if (document.querySelector(".nav-more")) return;
    ensureNewsLink(".nav");
    ensureNewsLink(".footer-nav");
  }

  function ensureCoinsLink(selector) {
    const container = document.querySelector(selector);
    if (!container) return;
    const exists = Array.from(container.querySelectorAll("a")).some((a) => {
      const href = (a.getAttribute("href") || "").trim().toLowerCase();
      return href.endsWith("/coins.html") || href === "./coins.html" || href === "coins.html";
    });
    if (exists) return;
    const link = document.createElement("a");
    link.href = "/coins.html";
    link.textContent = "Coins";
    const news = container.querySelector('a[href*="news"]');
    if (news && news.parentNode) {
      news.parentNode.insertBefore(link, news.nextSibling);
    } else {
      container.appendChild(link);
    }
  }

  function wireCoinsLinks() {
    if (document.querySelector(".nav-more")) return;
    ensureCoinsLink(".nav");
    ensureCoinsLink(".footer-nav");
  }

  /** Insert nav link if missing (fixes scattered menus on older pages). */
  function ensureNavLink(selector, href, text, afterHrefPart) {
    const container = document.querySelector(selector);
    if (!container || !href) return;
    const norm = href.toLowerCase();
    const exists = Array.from(container.querySelectorAll("a")).some((a) => {
      const h = (a.getAttribute("href") || "").trim().toLowerCase();
      return h === norm || h.endsWith(norm.replace("./", "").replace(/^\//, ""));
    });
    if (exists) return;
    const link = document.createElement("a");
    link.href = href;
    link.textContent = text;
    if (afterHrefPart) {
      const anchor = Array.from(container.querySelectorAll("a")).find((a) =>
        (a.getAttribute("href") || "").includes(afterHrefPart)
      );
      if (anchor && anchor.parentNode) {
        anchor.insertAdjacentElement("afterend", link);
        return;
      }
    }
    container.appendChild(link);
  }

  function wireStandardNav() {
    if (document.querySelector(".nav-more")) return;
    ensureNavLink(".nav", "/coins.html", "Coins", "index");
    ensureNavLink(".nav", "/developers.html", "Developers", "coins");
    ensureNavLink(".nav", "/downloads.html", "Downloads", "developers");
    ensureNavLink(".nav", "/fuzz-campaigns.html", "Fuzz", "downloads");
    ensureNavLink(".footer-nav", "/research.html", "Research", "coins");
  }

  function ensureFooterLink(nav, href, text) {
    if (!nav || !href) return;
    const norm = href.toLowerCase();
    const exists = Array.from(nav.querySelectorAll("a")).some((a) => {
      const h = (a.getAttribute("href") || "").trim().toLowerCase();
      return h === norm || h.endsWith(norm.replace("https://", ""));
    });
    if (exists) return;
    const link = document.createElement("a");
    link.href = href;
    link.textContent = text;
    if (href.startsWith("http")) {
      link.target = "_blank";
      link.rel = "noreferrer";
    }
    nav.prepend(link);
  }

  function wireCommunityFooter() {
    if (document.querySelector(".footer-nav-cols")) return;
    document.querySelectorAll(".footer-nav").forEach((nav) => {
      ensureFooterLink(nav, COMMUNITY.github, "GitHub");
    });
  }

  // GitHub Releases (and large /dist ISOs) must not be probed with fetch/HEAD from
  // hackme.tech: GitHub has no CORS ACAO, and HEAD of an 850MB ISO can stall the tab.
  // <a href> navigation is not CORS — set GitHub URLs directly.
  function resolveWindowsDownloadHref() {
    return CONFIG.windowsInstaller || CONFIG.windowsBundleLegacy || CONFIG.windowsBundle || "";
  }

  function resolveHackMeOSIsoHref() {
    return CONFIG.hackmeOSIso || CONFIG.hackmeOSIsoMirror || CONFIG.hackmeOSIsoLegacy || "";
  }

  function wireDownloadLinks() {
    setHref("download-win", CONFIG.windowsInstaller || CONFIG.windowsBundle);
    // "Portable ZIP" should point to the actually published asset.
    setHref("download-win-zip", CONFIG.windowsBundleLegacy || CONFIG.windowsBundle);
    setHref("download-win-gh", CONFIG.windowsInstallerGh);
    setHref("download-linux", CONFIG.linuxBundle);
    setHref("download-linux-deb", CONFIG.linuxDeb);
    setHref("download-linux-rpm", CONFIG.linuxRpm);
    setHref("download-linux-arch", CONFIG.linuxArch);
    setHref("download-linux-gh", CONFIG.linuxBundleGh);
    setHref("download-linux-docker-tar", CONFIG.linuxBundle);
    setHref("download-fuzzing-linux", CONFIG.fuzzingLinux);
    setHref("download-fuzzing-win", CONFIG.fuzzingWindows);
    setHref("download-fuzzing-build-linux", CONFIG.fuzzingBuildLinux);
    setHref("download-fuzzing-build-win", CONFIG.fuzzingBuildWindows);
    setHref("download-sha", CONFIG.shaSums);
    setHref("download-sha-gh", CONFIG.shaSumsGh);
    setHref("download-iso-sha", CONFIG.hackmeOSSha);
    setHref("download-iso-sha-card", CONFIG.hackmeOSSha);
    setHref("download-iso-gh", CONFIG.hackmeOSIsoGh);
    setHref("download-manifest", CONFIG.manifest);
    setHref("download-buildinfo", CONFIG.buildInfo);
    setHref("download-latest-json", CONFIG.latestJson || CONFIG.latestJsonGh);
    const verEl = document.getElementById("dl-release-ver");
    const verMeta = document.getElementById("dl-release-meta");
    const verLabel = CONFIG.releaseChannel || RELEASE_VER;
    if (verEl) verEl.textContent = verLabel;
    if (verMeta) verMeta.textContent = verLabel;
    const contactsVer = document.getElementById("contacts-release-ver");
    if (contactsVer) contactsVer.textContent = `release ${verLabel}`;
    const artNote = document.getElementById("dl-artifact-note");
    if (artNote && CONFIG.publishedArtifactVer) {
      artNote.textContent =
        "Installers are published at " +
        CONFIG.publishedArtifactVer +
        " — verify SHA256SUMS before install.";
    }
    const ghTag = document.getElementById("dl-github-release");
    if (ghTag && CONFIG.publishedArtifactVer) {
      ghTag.href = "https://github.com/jokeez/hackme/releases/tag/" + CONFIG.publishedArtifactVer;
      ghTag.textContent = "GitHub " + CONFIG.publishedArtifactVer;
    }
    const isoHref = resolveHackMeOSIsoHref();
    const isoBtn = document.getElementById("download-iso");
    const isoStat = document.getElementById("download-iso-status");
    if (isoBtn) {
      if (isoHref) {
        isoBtn.href = isoHref;
        isoBtn.classList.remove("btn-disabled");
        if (isoHref.startsWith("http")) {
          isoBtn.target = "_blank";
          isoBtn.rel = "noreferrer";
        }
        if (isoStat) isoStat.textContent = "Verify SHA256SUMS-iso.txt, then flash the ISO to the whole USB disk.";
      } else {
        isoBtn.href = "#hackme-os";
        if (isoStat) {
          isoStat.textContent =
            "ISO build publishing soon — watch News or build from source: scripts/release/iso/build_hackme_miner_iso.sh";
        }
      }
    }
  }

  /** Public hackme.tech nginx exposes read APIs under /pool/api; dev localhost uses /api. */
  function apiRoot() {
    const h = (window.location.hostname || "").toLowerCase();
    if (h === "localhost" || h === "127.0.0.1" || h === "") return "/api";
    return "/pool/api";
  }

  /** Coordinator HTTP API (work stats — fast, authoritative for pool hash / difficulty). */
  function coordinatorApi(path) {
    const p = String(path || "").startsWith("/") ? path : `/${path}`;
    const h = (window.location.hostname || "").toLowerCase();
    if (h === "localhost" || h === "127.0.0.1" || h === "") {
      return `/pool/coordinator${p}`;
    }
    return `/pool/coordinator${p}`;
  }

  const API_PROBE_MS = 4500;
  const POOL_CACHE_KEY = "hackme.pool.stats.v2";

  function readPoolCache() {
    try {
      const raw = localStorage.getItem(POOL_CACHE_KEY);
      return raw ? JSON.parse(raw) : null;
    } catch (_) {
      return null;
    }
  }

  function writePoolCache(data) {
    try {
      localStorage.setItem(POOL_CACHE_KEY, JSON.stringify({ ...data, ts: Date.now() }));
    } catch (_) {}
  }

  function fmtAgo(ts) {
    const t = Number(ts);
    if (!Number.isFinite(t) || t <= 0) return "";
    const sec = Math.max(0, Math.floor((Date.now() - t) / 1000));
    if (sec < 60) return `${sec}s ago`;
    if (sec < 3600) return `${Math.floor(sec / 60)}m ago`;
    return `${Math.floor(sec / 3600)}h ago`;
  }

  function setPoolUpdated(label, degraded) {
    const el = document.getElementById("pool-live-updated");
    if (!el) return;
    el.textContent = label;
    el.classList.toggle("pool-degraded-label", !!degraded);
  }

  function paintPoolRow(data, opts) {
    const degraded = !!(opts && opts.degraded);
    const skeleton = !!(opts && opts.skeleton);
    const ids = [
      "pool-live-hash",
      "pool-live-workers",
      "pool-live-height",
      "pool-live-reward",
      "pool-live-diff",
      "pool-live-status",
    ];
    ids.forEach((id) => {
      const el = document.getElementById(id);
      if (!el) return;
      el.classList.toggle("pool-skeleton", skeleton);
      el.classList.toggle("pool-degraded", degraded);
    });
    if (!data) return;
    const hashEl = document.getElementById("pool-live-hash");
    const wEl = document.getElementById("pool-live-workers");
    const hEl = document.getElementById("pool-live-height");
    const rEl = document.getElementById("pool-live-reward");
    const dEl = document.getElementById("pool-live-diff");
    const sEl = document.getElementById("pool-live-status");
    if (hashEl && data.hash != null) {
      hashEl.textContent = data.hash;
      if (data.hashTitle) hashEl.title = data.hashTitle;
    }
    if (wEl && data.workers != null) wEl.textContent = data.workers;
    if (hEl && data.height != null) hEl.textContent = data.height;
    if (rEl && data.reward != null) rEl.textContent = data.reward;
    if (dEl && data.diff != null) dEl.textContent = data.diff;
    if (sEl && data.status != null) sEl.textContent = data.status;
    // Hero mirrors (homepage live strip) — keep in sync with table cells.
    const heroHash = document.getElementById("hero-live-hash");
    const heroWorkers = document.getElementById("hero-live-workers");
    const heroHeight = document.getElementById("hero-live-height");
    if (heroHash && data.hash != null) {
      heroHash.textContent = data.hash;
      if (data.hashTitle) heroHash.title = data.hashTitle;
    }
    if (heroWorkers && data.workers != null) heroWorkers.textContent = data.workers;
    if (heroHeight && data.height != null) heroHeight.textContent = data.height;
    if (data.ts) {
      const ago = fmtAgo(data.ts);
      setPoolUpdated(
        degraded ? `Last known · ${ago} · degraded` : ago ? `Updated ${ago}` : "live",
        degraded
      );
    }
  }

  /** Keep last-known workers/height, but never headline a cached GH/s figure. */
  function cacheWithoutHeadlineGHS(cache) {
    if (!cache || typeof cache !== "object") return cache;
    const copy = Object.assign({}, cache);
    copy.hash = "—";
    copy.diff = "—";
    copy.hashTitle = "Waiting for delivered verified shares.";
    return copy;
  }

  function hideHeadlineGHS() {
    ["pool-live-hash", "pool-live-diff", "hero-live-hash"].forEach((id) => {
      const el = document.getElementById(id);
      if (!el) return;
      el.textContent = "—";
      el.title = "Waiting for delivered verified shares.";
    });
  }

  function hydratePoolFromCache() {
    const cache = readPoolCache();
    if (!cache) {
      setPoolUpdated("fetching…", false);
      paintPoolRow(null, { skeleton: true });
      hideHeadlineGHS();
      return;
    }
    paintPoolRow(cacheWithoutHeadlineGHS(cache), { degraded: true });
    hideHeadlineGHS();
  }

  async function fetchJson(url, timeoutMs = API_PROBE_MS) {
    const ctrl = new AbortController();
    const timer = setTimeout(() => ctrl.abort(), timeoutMs);
    try {
      const resp = await fetch(url, { cache: "no-store", signal: ctrl.signal });
      if (!resp.ok) return null;
      return await resp.json();
    } catch (_) {
      return null;
    } finally {
      clearTimeout(timer);
    }
  }

  function paintDomainMeta() {
    const domainEl = document.getElementById("site-domain-status");
    const liveEl = document.getElementById("site-live-status");
    const relEl = document.getElementById("site-release-channel");
    if (domainEl) domainEl.textContent = window.location.hostname || "hackme.tech";
    if (liveEl) liveEl.textContent = "checking…";
    if (relEl) relEl.textContent = CONFIG.releaseChannel || RELEASE_VER;
    return { liveEl };
  }

  function escapeHtml(v) {
    return String(v || "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function statusClass(status) {
    const s = String(status || "").toLowerCase();
    if (s === "deployed") return "news-status news-status-deployed";
    if (s === "monitoring") return "news-status news-status-monitoring";
    return "news-status";
  }

  function parseDateSafe(v) {
    const t = Date.parse(v);
    return Number.isFinite(t) ? t : 0;
  }

  function shortHash(v, n = 20) {
    const s = String(v || "").trim();
    if (!s) return "—";
    return s.length > n ? `${s.slice(0, n)}…` : s;
  }

  async function renderNewsHealth() {
    const heightEl = document.getElementById("news-health-height");
    if (!heightEl) return;
    const tipEl = document.getElementById("news-health-tip");
    const hashrateEl = document.getElementById("news-health-hashrate");
    const miningEl = document.getElementById("news-health-mining");
    const acceptEl = document.getElementById("news-health-accept");
    const schedEl = document.getElementById("news-health-sched");
    const shared = window.HackMeDeliveredGHS;
    const [global, work] = await Promise.all([
      fetchJson(`${apiRoot()}/global/metrics`),
      shared
        ? Promise.resolve(shared.getWork() || shared.refresh())
        : fetchJson(coordinatorApi("/api/work/stats")),
    ]);
    if (!global && !work) {
      heightEl.textContent = "—";
      if (tipEl) tipEl.textContent = "—";
      if (hashrateEl) hashrateEl.textContent = "—";
      if (miningEl) miningEl.textContent = "degraded";
      if (acceptEl) acceptEl.textContent = "—";
      if (schedEl) schedEl.textContent = "—";
      return;
    }
    const height = Number(
      (global && global.chain && global.chain.tip_height != null && global.chain.tip_height) ||
        (work && work.chain_height) ||
        0
    );
    const tip = String((global && global.chain && global.chain.tip_hash) || "");
    const kind = String((work && work.pool_hashrate_kind) || "");
    // Honest search throughput: delivered verified shares, then public pool_hashrate_gh_s.
    const deliveredGH = Number(work && work.pool_hashrate_gh_s_delivered);
    const kindReady = kind === "delivered_verified_shares_10m";
    const ghPow = Number.isFinite(deliveredGH) && deliveredGH > 0
      ? deliveredGH
      : kindReady
        ? Number(work && work.pool_hashrate_gh_s)
        : NaN;
    let poolTH = NaN;
    const mock = !!(global && global.network && global.network.global_mock === true);
    if (Number.isFinite(ghPow) && ghPow > 0) {
      poolTH = ghPow / 1000;
    } else {
      const netDel = Number(global && global.network && global.network.pool_hashrate_gh_s_delivered);
      if (Number.isFinite(netDel) && netDel > 0) poolTH = netDel / 1000;
    }
    if ((!Number.isFinite(poolTH) || poolTH <= 0) && Number.isFinite(ghPow) && ghPow > 0) {
      poolTH = ghPow / 1000;
    }
    heightEl.textContent = Number.isFinite(height) && height > 0 ? Math.floor(height).toLocaleString("en-US") : "—";
    if (tipEl) {
      tipEl.textContent = tip ? shortHash(tip, 22) : "—";
      tipEl.title = tip || "";
    }
    if (hashrateEl) {
      hashrateEl.textContent =
        Number.isFinite(poolTH) && poolTH > 0
          ? !mock && shared && typeof shared.fmtPoolGHS === "function"
            ? shared.fmtPoolGHS(poolTH * 1000)
            : fmtPoolHashrateTHS(poolTH, mock)
          : "—";
    }
    const onlineRaw =
      (work && work.workers_online != null) ? work.workers_online
        : (work && work.miners != null) ? work.miners
        : (global && global.work && global.work.workers_online != null) ? global.work.workers_online
        : (global && global.work && global.work.miners != null) ? global.work.miners
        : null;
    const online = Number(onlineRaw != null ? onlineRaw : 0);
    if (miningEl) {
      miningEl.textContent = online > 0 ? `${online} online` : work || global ? "0 online" : "—";
    }
    if (acceptEl) {
      const acc = Number(work && work.signed_submits_accepted);
      const rej = Number(work && work.signed_submits_rejected);
      const tot = (Number.isFinite(acc) ? acc : 0) + (Number.isFinite(rej) ? rej : 0);
      acceptEl.textContent = tot > 0 ? `${((acc / tot) * 100).toFixed(1)}%` : "—";
    }
    if (schedEl) {
      const mode = String((work && work.scheduler_mode) || "");
      const orders = work && work.orders_active === true;
      schedEl.textContent = mode ? (orders ? `${mode} · orders` : mode) : "—";
    }
  }

  async function renderNewsPage() {
    const listEl = document.getElementById("news-list");
    if (!listEl) return;
    const filtersEl = document.getElementById("news-tag-filters");
    const searchEl = document.getElementById("news-search");
    const featuredEl = document.getElementById("news-featured");
    const emptyEl = document.getElementById("news-empty");
    // Collapse noisy tag cloud: aliases + primary row + "More tags".
    const TAG_ALIASES = {
      fuzz: "fuzzing",
      infra: "infrastructure",
      oss: "oss-cve",
      "hackme-os": "iso",
      product: "release",
      production: "release",
      news: null,
      announcement: "release",
      opensource: "oss-cve",
    };
    const PRIMARY_TAGS = [
      "release",
      "mining",
      "security",
      "fuzzing",
      "research",
      "pool",
      "ops",
      "infrastructure",
    ];
    function normalizeTag(tag) {
      const key = String(tag || "")
        .trim()
        .toLowerCase();
      if (!key) return null;
      if (Object.prototype.hasOwnProperty.call(TAG_ALIASES, key)) {
        return TAG_ALIASES[key];
      }
      return key;
    }
    function itemTags(it) {
      return Array.from(
        new Set((Array.isArray(it.tags) ? it.tags : []).map(normalizeTag).filter(Boolean))
      );
    }
    let items = [];
    async function fetchNewsItems(url) {
      const resolved = url.startsWith("/") ? url : new URL(url, `${window.location.origin}/`).pathname;
      const resp = await fetch(resolved, { cache: "no-store" });
      if (!resp.ok) throw new Error(`news unavailable (${url})`);
      const body = await resp.json();
      return Array.isArray(body.items) ? body.items.slice() : [];
    }
    try {
      // Chunked display archive (CDN-safe) → single display → full bot JSON → 12 recent.
      let loaded = false;
      try {
        const idxResp = await fetch(CONFIG.newsDisplayIndex, { cache: "no-store" });
        if (idxResp.ok) {
          const idx = await idxResp.json();
          const parts = await Promise.all(
            (idx.chunks || []).map((url) => fetchNewsItems(url))
          );
          items = parts.flat();
          if (items.length > 0) loaded = true;
        }
      } catch (_) {}
      if (!loaded) {
        for (const url of [CONFIG.newsDisplay, CONFIG.newsArchive, CONFIG.newsFeed]) {
          try {
            items = await fetchNewsItems(url);
            if (items.length > 0) break;
          } catch (_) {}
        }
      }
      // Enrich / override recent ids from compact feed (telegram/discord blocks).
      try {
        const recent = await fetchNewsItems(CONFIG.newsFeed);
        const byId = new Map(items.map((it) => [it.id, it]));
        for (const it of recent) {
          if (it.id) byId.set(it.id, { ...byId.get(it.id), ...it });
        }
        items = Array.from(byId.values());
      } catch (_) {}
    } catch (_) {
      if (emptyEl) {
        emptyEl.classList.remove("hidden");
        emptyEl.textContent = "News feed is temporarily unavailable.";
      }
      return;
    }
    items.sort((a, b) => parseDateSafe(b.date) - parseDateSafe(a.date));
    const tags = Array.from(new Set(items.flatMap((it) => itemTags(it)))).sort((a, b) =>
      String(a).localeCompare(String(b))
    );
    const primary = PRIMARY_TAGS.filter((t) => tags.includes(t));
    const secondary = tags.filter((t) => !PRIMARY_TAGS.includes(t));

    let activeTag = "all";
    let query = "";
    let showMore = false;
    let didHashScroll = false;
    try {
      const q = new URLSearchParams(window.location.search).get("tag");
      const n = normalizeTag(q);
      if (n && tags.includes(n)) activeTag = n;
      if (n && secondary.includes(n)) showMore = true;
    } catch (_) {}

    function setTag(tag) {
      activeTag = tag || "all";
      try {
        const url = new URL(window.location.href);
        if (activeTag === "all") url.searchParams.delete("tag");
        else url.searchParams.set("tag", activeTag);
        window.history.replaceState({}, "", url);
      } catch (_) {}
      renderList();
      renderFilters();
    }

    function renderFilters() {
      if (!filtersEl) return;
      const visible = showMore ? [...primary, ...secondary] : primary;
      const btns = ["all", ...visible]
        .map((tag) => {
          const active = activeTag === tag ? " active" : "";
          const label = tag === "all" ? "All" : String(tag);
          return `<button type="button" class="news-filter-btn${active}" data-tag="${escapeHtml(tag)}">${escapeHtml(label)}</button>`;
        })
        .join("");
      const moreLabel = showMore ? "Fewer tags" : `More tags (${secondary.length})`;
      const moreBtn =
        secondary.length > 0
          ? `<button type="button" class="news-filter-btn news-filter-more" data-more="1">${escapeHtml(moreLabel)}</button>`
          : "";
      filtersEl.innerHTML = btns + moreBtn;
      filtersEl.querySelectorAll(".news-filter-btn").forEach((btn) => {
        btn.addEventListener("click", () => {
          if (btn.getAttribute("data-more")) {
            showMore = !showMore;
            renderFilters();
            return;
          }
          setTag(btn.getAttribute("data-tag") || "all");
        });
      });
    }

    function linkifyEscaped(escaped) {
      return String(escaped || "").replace(/https?:\/\/[^\s<]+/g, (raw) => {
        const url = raw.replace(/[),.;]+$/g, "");
        const trail = raw.slice(url.length);
        return `<a class="news-inline-link" href="${url}" target="_blank" rel="noreferrer">${url}</a>${trail}`;
      });
    }

    function monthLabel(dateStr) {
      const t = parseDateSafe(dateStr);
      if (!t) return "";
      return new Date(t).toLocaleDateString("en-GB", {
        month: "long",
        year: "numeric",
        timeZone: "UTC",
      });
    }

    function renderItem(it, featured) {
      const id = escapeHtml(it.id || "");
      const title = escapeHtml(it.title);
      const summary = escapeHtml(it.summary);
      const impact = linkifyEscaped(escapeHtml(it.impact));
      const action = linkifyEscaped(escapeHtml(it.action));
      const date = escapeHtml(it.date);
      const status = escapeHtml(it.status || "update");
      const tagsHtml = itemTags(it)
        .map(
          (tag) =>
            `<button type="button" class="news-tag" data-tag="${escapeHtml(tag)}">#${escapeHtml(tag)}</button>`
        )
        .join("");
      const href = id ? `#${id}` : "";
      const open = featured ? " open" : "";
      return `
        <article class="news-card${featured ? " news-card-feature" : ""}" id="${id}">
          <div class="news-head">
            <div class="news-title-block">
              <a class="news-permalink" href="${href}" aria-label="Link to this update">${date}</a>
              <h3 class="news-title"><a href="${href}">${title}</a></h3>
            </div>
            <span class="${statusClass(status)}">${status}</span>
          </div>
          <p class="news-summary">${summary}</p>
          <details class="news-details"${open}>
            <summary>Impact and what to do</summary>
            <div class="news-meta">
              <p><strong>Impact.</strong> ${impact}</p>
              <p><strong>Action.</strong> ${action}</p>
            </div>
          </details>
          <div class="news-tags">${tagsHtml}</div>
        </article>
      `;
    }

    function matches(it) {
      const t = itemTags(it);
      if (activeTag !== "all" && !t.includes(activeTag)) return false;
      if (!query) return true;
      const hay = [it.title, it.summary, it.impact, it.action, ...t].join(" ").toLowerCase();
      return hay.includes(query);
    }

    function bindCardTags(root) {
      if (!root) return;
      root.querySelectorAll(".news-tag[data-tag]").forEach((el) => {
        el.addEventListener("click", () => {
          const tag = el.getAttribute("data-tag") || "all";
          if (secondary.includes(tag)) showMore = true;
          setTag(tag);
        });
      });
    }

    function renderList() {
      const filtered = items.filter(matches);
      const countEl = document.getElementById("news-count");
      if (countEl) {
        countEl.textContent =
          filtered.length === items.length
            ? `${items.length} updates`
            : `${filtered.length} of ${items.length}`;
      }
      const head = document.querySelector("#news-featured-wrap .panel-head h2");
      const filteredView = activeTag !== "all" || query !== "";
      if (head) head.textContent = filteredView ? "Top match" : "Featured update";
      if (featuredEl) {
        featuredEl.innerHTML = filtered.length > 0 ? renderItem(filtered[0], true) : "";
        bindCardTags(featuredEl);
      }
      const wrap = document.getElementById("news-featured-wrap");
      if (wrap) wrap.classList.toggle("hidden", filtered.length === 0);
      let html = "";
      let lastMonth = "";
      filtered.slice(1).forEach((it) => {
        const month = monthLabel(it.date);
        if (month && month !== lastMonth) {
          html += `<h3 class="news-month">${escapeHtml(month)}</h3>`;
          lastMonth = month;
        }
        html += renderItem(it, false);
      });
      listEl.innerHTML = html;
      bindCardTags(listEl);
      if (emptyEl) emptyEl.classList.toggle("hidden", filtered.length > 0);
      const hash = window.location.hash.replace(/^#/, "");
      if (!didHashScroll && hash) {
        didHashScroll = true;
        const target = document.getElementById(hash);
        if (target) {
          const details = target.querySelector(".news-details");
          if (details) details.open = true;
          target.scrollIntoView({ block: "start" });
        }
      }
    }

    if (searchEl) {
      searchEl.addEventListener("input", () => {
        query = String(searchEl.value || "").trim().toLowerCase();
        renderList();
      });
    }
    renderFilters();
    renderList();
  }

  async function loadPoolOverview() {
    const hashEl = document.getElementById("pool-live-hash");
    const wEl = document.getElementById("pool-live-workers");
    const hEl = document.getElementById("pool-live-height");
    const rEl = document.getElementById("pool-live-reward");
    const dEl = document.getElementById("pool-live-diff");
    const sEl = document.getElementById("pool-live-status");
    if (!hashEl || !hEl || !rEl || !dEl || !sEl) return;

    const cached = readPoolCache();
    if (cached && hashEl.textContent === "—") {
      paintPoolRow(cacheWithoutHeadlineGHS(cached), { degraded: true });
      hideHeadlineGHS();
    }

    const root = apiRoot();
    const shared = window.HackMeDeliveredGHS;
    const [global, work] = await Promise.all([
      fetchJson(`${root}/global/metrics`),
      shared
        ? Promise.resolve(shared.getWork() || shared.refresh())
        : fetchJson(coordinatorApi("/api/work/stats")),
    ]);

    if (!global && !work) {
      if (cached) {
        paintPoolRow(cacheWithoutHeadlineGHS(cached), { degraded: true });
        hideHeadlineGHS();
        return;
      }
      paintPoolRow(
        {
          hash: "—",
          workers: "—",
          height: "—",
          reward: "—",
          diff: "—",
          status: "degraded",
        },
        { degraded: true }
      );
      setPoolUpdated("API unreachable · no cache", true);
      return;
    }

    // Honest pool hash: delivered verified shares. Board/device Σ is display only.
    let poolTH = NaN;
    let poolMock = false;
    const workBlob = work || (global && global.work) || null;
    const kind = String((workBlob && workBlob.pool_hashrate_kind) || "");
    const deliveredGH = Number(workBlob && workBlob.pool_hashrate_gh_s_delivered);
    const kindReady = kind === "delivered_verified_shares_10m";
    const ghPow = Number.isFinite(deliveredGH) && deliveredGH > 0
      ? deliveredGH
      : kindReady
        ? Number(workBlob && workBlob.pool_hashrate_gh_s)
        : NaN;
    if (Number.isFinite(ghPow) && ghPow > 0) {
      poolTH = ghPow / 1000;
    }
    if ((!Number.isFinite(poolTH) || poolTH <= 0) && global && global.network) {
      const netDel = Number(global.network.pool_hashrate_gh_s_delivered);
      if (Number.isFinite(netDel) && netDel > 0) poolTH = netDel / 1000;
      poolMock = global.network.global_mock === true;
    }
    if ((!Number.isFinite(poolTH) || poolTH <= 0) && Number.isFinite(ghPow) && ghPow > 0) {
      poolTH = ghPow / 1000;
    }

    let hashText = "—";
    let hashTitle = "Pool aggregate unavailable.";
    if (Number.isFinite(poolTH) && poolTH > 0) {
      hashText =
        !poolMock && shared && typeof shared.fmtPoolGHS === "function"
          ? shared.fmtPoolGHS(poolTH * 1000)
          : fmtPoolHashrateTHS(poolTH, poolMock);
      const deviceGH = Number(workBlob && workBlob.pool_hashrate_gh_s_device);
      hashTitle = poolMock
        ? "Simulated totals (HACKME_NETWORK_MOCK)."
        : kind === "delivered_verified_shares_10m" || Number(workBlob && workBlob.pool_hashrate_gh_s_delivered) > 0
          ? "Verified share work (~10m). Board/device display Σ is separate and is not block-search throughput."
          : kind === "delivered_unavailable"
            ? "Delivered share window not ready. Board/device display Σ is not block-search throughput."
            : "Live coordinator aggregate (sub-1 TH/s shown as GH/s).";
      if (!poolMock && Number.isFinite(deviceGH) && deviceGH > 0) {
        hashTitle += " Board display Σ ≈ " + deviceGH.toFixed(2) + " GH/s.";
      }
    }

    let tipHeight = NaN;
    if (global && global.chain) {
      const canon = Number(global.chain.canonical_tip_height);
      const local = Number(global.chain.tip_height);
      if (Number.isFinite(canon) && canon > 0) tipHeight = canon;
      else if (Number.isFinite(local) && local >= 0) tipHeight = local;
    }
    if (!Number.isFinite(tipHeight) || tipHeight < 0) {
      const wc = work && work.canonical_tip_height != null ? Number(work.canonical_tip_height) : NaN;
      if (Number.isFinite(wc) && wc > 0) tipHeight = wc;
      else tipHeight = Number(work && work.tip_height);
    }
    const heightText =
      Number.isFinite(tipHeight) && tipHeight >= 0
        ? Math.floor(tipHeight).toLocaleString("en-US")
        : "—";

    // Exact pool target_mod is redacted on public edges; show delivered share rate instead.
    const pd = work && work.pool_display && typeof work.pool_display === "object" ? work.pool_display : null;
    const deliveredTile = Number(work && work.pool_hashrate_gh_s_delivered);
    const kindTile = String((work && work.pool_hashrate_kind) || (pd && pd.hashrate_kind) || "");
    const gh =
      Number.isFinite(deliveredTile) && deliveredTile > 0
        ? deliveredTile
        : kindTile === "delivered_verified_shares_10m"
          ? Number(
              (pd && pd.hashrate_gh_s) ||
                (work && (work.pool_hashrate_gh_s != null ? work.pool_hashrate_gh_s : work.hashrate_hs / 1e9)) ||
                (global && global.work && global.work.pool_hashrate_gh_s)
            )
          : NaN;
    const diffText = (() => {
      if (!Number.isFinite(gh) || gh <= 0) return "—";
      if (shared && typeof shared.fmtPoolGHS === "function") return shared.fmtPoolGHS(gh);
      if (gh >= 1000) return `${(gh / 1000).toFixed(2)} TH/s`;
      const ghStr = gh < 0.01 ? gh.toFixed(4) : gh < 1 ? gh.toFixed(2) : gh.toFixed(1);
      return `${ghStr} GH/s`;
    })();

    let reward = Number((pd && pd.base_reward_hmc) || (work && work.base_reward_hmc));
    if (!Number.isFinite(reward) || reward <= 0) {
      reward = Number((pd && pd.found_bonus_hmc) || (work && work.found_bonus_hmc));
    }
    const rewardText = Number.isFinite(reward) && reward > 0 ? `${reward.toFixed(6)} HMC` : "—";

    const onlineRaw =
      (work && work.workers_online != null) ? work.workers_online
        : (work && work.miners != null) ? work.miners
        : (pd && pd.workers_online != null) ? pd.workers_online
        : (pd && pd.miners != null) ? pd.miners
        : (global && global.work && global.work.workers_online != null) ? global.work.workers_online
        : (global && global.work && global.work.miners != null) ? global.work.miners
        : null;
    const online = Number(onlineRaw != null ? onlineRaw : NaN);
    const miners = Number.isFinite(online) && online >= 0 ? online : NaN;
    const workersText = Number.isFinite(miners) && miners >= 0 ? String(Math.floor(miners)) : "—";

    const poolOk =
      (global && global.work && global.work.ok) ||
      (work && (work.ok === true || work.workers_online != null || work.hashrate_hs != null));
    let statusText = "degraded";
    if (poolOk) {
      statusText = miners > 0 ? "online" : "online · idle";
    }

    const snapshot = {
      hash: hashText,
      hashTitle,
      workers: workersText,
      height: heightText,
      reward: rewardText,
      diff: diffText,
      status: statusText,
      ts: Date.now(),
    };
    writePoolCache(snapshot);
    paintPoolRow(snapshot, { degraded: statusText === "degraded" });
    if (hashEl) hashEl.title = hashTitle;
    if (dEl) {
      dEl.title = "Delivered verified share work. Exact pool target_mod is redacted on the public edge.";
    }
    if (wEl) {
      wEl.title = "Workers with recent submit activity (public coordinator).";
    }
  }

  async function updateLiveStatus(liveEl) {
    if (!liveEl) return;
    const work = await fetchJson(coordinatorApi("/api/work/stats"), 3500);
    if (work && (work.ok === true || work.workers_online != null || work.hashrate_hs != null)) {
      liveEl.textContent = "online";
      return;
    }
    const global = await fetchJson(`${apiRoot()}/global/metrics`, 3500);
    liveEl.textContent = global && global.work && global.work.ok ? "online" : "degraded";
  }

  const { liveEl } = paintDomainMeta();
  wireExplorerLinks();
  wireNewsLinks();
  wireCoinsLinks();
  wireStandardNav();
  wireCommunityFooter();
  wireDownloadLinks();
  {
    const href = resolveWindowsDownloadHref();
    setHref("download-win", href);
    const primary = document.getElementById("download-win");
    if (primary && href && href.endsWith(".exe") && !primary.hidden) {
      primary.textContent = "Download HackMe Setup (.exe)";
    }
  }
  void renderNewsPage();
  void renderNewsHealth();
  hydratePoolFromCache();
  void updateLiveStatus(liveEl);
  void loadPoolOverview();
  if (window.HackMeDeliveredGHS && typeof window.HackMeDeliveredGHS.subscribe === "function") {
    window.HackMeDeliveredGHS.subscribe(() => {
      void loadPoolOverview();
      void renderNewsHealth();
    });
  }
  setInterval(() => updateLiveStatus(liveEl), 15000);
  setInterval(loadPoolOverview, 12000);
  setInterval(renderNewsHealth, 20000);
})();

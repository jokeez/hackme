#!/usr/bin/env node
"use strict";

const fs = require("fs");
const path = require("path");
const vm = require("vm");

const ROOT = path.resolve(__dirname, "../..");
const SITE = path.join(ROOT, "web/site");

function fail(msg) {
  console.error("FAIL:", msg);
  process.exit(1);
}

function makeClassList(el) {
  const set = new Set();
  return {
    add(...xs) {
      xs.forEach((x) => set.add(x));
      el.className = [...set].join(" ");
    },
    remove(...xs) {
      xs.forEach((x) => set.delete(x));
      el.className = [...set].join(" ");
    },
    toggle(x, on) {
      if (on === true) set.add(x);
      else if (on === false) set.delete(x);
      else if (set.has(x)) set.delete(x);
      else set.add(x);
      el.className = [...set].join(" ");
    },
    contains(x) {
      return set.has(x);
    },
    _set: set,
  };
}

function harvest(el, html) {
  const classRe = /class="([^"]+)"/g;
  let m;
  while ((m = classRe.exec(html))) {
    m[1].split(/\s+/).forEach((cls) => {
      if (!cls) return;
      if (!el._byClass[cls]) {
        const stub = makeEl("div");
        stub.className = cls;
        stub.classList.add(...cls.split(/\s+/));
        stub.parentNode = el;
        el._byClass[cls] = stub;
        el.children.push(stub);
      }
    });
  }
  const idRe = /id="([^"]+)"/g;
  while ((m = idRe.exec(html))) {
    if (!el._byId[m[1]]) {
      const stub = makeEl("div");
      stub.id = m[1];
      stub.parentNode = el;
      el._byId[m[1]] = stub;
      el.children.push(stub);
    }
  }
}

function makeEl(tag) {
  const el = {
    tagName: String(tag || "div").toUpperCase(),
    children: [],
    className: "",
    id: "",
    dataset: {},
    attributes: {},
    style: {
      animationPlayState: "",
      animation: "",
      animationDuration: "",
      setProperty() {},
    },
    parentNode: null,
    hidden: false,
    href: "",
    _html: "",
    _text: "",
    _byClass: {},
    _byId: {},
    listeners: {},
  };
  el.classList = makeClassList(el);
  el.setAttribute = (k, v) => {
    el.attributes[k] = String(v);
    if (k === "class") {
      el.className = String(v);
      String(v)
        .split(/\s+/)
        .forEach((c) => c && el.classList.add(c));
    }
    if (k === "id") el.id = String(v);
    if (k.startsWith("data-")) {
      const camel = k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      el.dataset[camel] = String(v);
    }
  };
  el.getAttribute = (k) => (k in el.attributes ? el.attributes[k] : null);
  el.removeAttribute = (k) => {
    delete el.attributes[k];
  };
  el.appendChild = (c) => {
    c.parentNode = el;
    el.children.push(c);
    return c;
  };
  el.insertAdjacentElement = (pos, node) => {
    node.parentNode = el.parentNode || el;
    const host = el.parentNode && el.parentNode.children ? el.parentNode : el;
    if (host.children) host.children.push(node);
    if (typeof document !== "undefined" && document._nodes) document._nodes.push(node);
    return node;
  };
  el.insertAdjacentHTML = (_pos, html) => {
    el._html += String(html);
    harvest(el, String(html));
  };
  el.replaceChildren = () => {
    el.children = [];
    el._html = "";
    el._byClass = {};
    el._byId = {};
  };
  el.addEventListener = (type, fn) => {
    (el.listeners[type] ||= []).push(fn);
  };
  el.remove = () => {
    if (!el.parentNode || !el.parentNode.children) return;
    el.parentNode.children = el.parentNode.children.filter((c) => c !== el);
  };
  el.querySelector = (sel) => queryFrom(el, sel);
  el.querySelectorAll = (sel) => queryAllFrom(el, sel);
  Object.defineProperty(el, "innerHTML", {
    get() {
      return el._html;
    },
    set(v) {
      el._html = String(v);
      el.children = [];
      el._byClass = {};
      el._byId = {};
      harvest(el, el._html);
    },
  });
  Object.defineProperty(el, "textContent", {
    get() {
      return el._text;
    },
    set(v) {
      el._text = v == null ? "" : String(v);
    },
  });
  Object.defineProperty(el, "offsetWidth", { get: () => 1 });
  return el;
}

function matches(el, sel) {
  if (!el || !sel) return false;
  if (sel.startsWith(".")) {
    const cls = sel.slice(1);
    return el.classList.contains(cls) || String(el.className).split(/\s+/).includes(cls);
  }
  if (sel.startsWith("#")) return el.id === sel.slice(1);
  if (sel.includes(".")) {
    const [tag, cls] = sel.split(".");
    return (!tag || el.tagName === tag.toUpperCase()) && matches(el, "." + cls);
  }
  if (sel.startsWith("script[")) return el.tagName === "SCRIPT";
  if (sel.startsWith("link[")) return el.tagName === "LINK";
  return el.tagName === sel.toUpperCase();
}

function walk(root, out) {
  if (!root) return;
  out.push(root);
  (root.children || []).forEach((c) => walk(c, out));
  Object.values(root._byClass || {}).forEach((c) => {
    if (!out.includes(c)) walk(c, out);
  });
  Object.values(root._byId || {}).forEach((c) => {
    if (!out.includes(c)) walk(c, out);
  });
}

function queryFrom(root, sel) {
  const all = [];
  walk(root, all);
  return all.find((el) => matches(el, sel)) || null;
}

function queryAllFrom(root, sel) {
  const all = [];
  walk(root, all);
  return all.filter((el) => matches(el, sel));
}

function installDOM() {
  const documentElement = makeEl("html");
  const head = makeEl("head");
  const body = makeEl("body");
  documentElement.appendChild(head);
  documentElement.appendChild(body);

  const header = makeEl("header");
  header.className = "topbar";
  header.classList.add("topbar");
  body.appendChild(header);

  const ticker = makeEl("div");
  ticker.className = "disclosure-ticker disclosure-ticker-slot";
  ticker.classList.add("disclosure-ticker", "disclosure-ticker-slot");
  const bar = makeEl("div");
  bar.className = "dt-bar dt-bar--skeleton";
  bar.classList.add("dt-bar", "dt-bar--skeleton");
  ticker.appendChild(bar);
  body.appendChild(ticker);

  const ids = [
    "hero-live-hash",
    "hero-live-workers",
    "hero-live-height",
    "pool-live-hash",
    "pool-live-workers",
    "pool-live-height",
    "pool-live-reward",
    "pool-live-diff",
    "pool-live-status",
    "pool-live-updated",
    "coins-live-stats",
    "coins-grid",
    "site-live-status",
    "news-health-height",
    "news-health-tip",
    "news-health-hashrate",
    "news-health-mining",
    "news-health-accept",
    "news-health-sched",
    "poolStats",
    "poolStatsSummary",
    "workStats",
    "workStatsSummary",
    "status",
    "addrFind",
    "addrInput",
    "addrResult",
  ];
  const byId = {};
  ids.forEach((id) => {
    const el = makeEl(id === "coins-grid" ? "div" : "span");
    el.id = id;
    el.textContent = "—";
    byId[id] = el;
    body.appendChild(el);
  });

  const nodes = [documentElement, head, body, header, ticker, bar, ...Object.values(byId)];
  const document = {
    readyState: "complete",
    hidden: false,
    documentElement,
    head,
    body,
    _nodes: nodes,
    createElement: (tag) => {
      const el = makeEl(tag);
      nodes.push(el);
      return el;
    },
    querySelector(sel) {
      if (sel === "header.topbar") return header;
      if (sel === ".disclosure-ticker") return ticker;
      const fromDoc = queryFrom(documentElement, sel);
      if (fromDoc) return fromDoc;
      for (const n of nodes) {
        const hit = queryFrom(n, sel);
        if (hit) return hit;
      }
      return queryFrom(ticker, sel);
    },
    querySelectorAll(sel) {
      const out = [];
      const seen = new Set();
      const consider = (root) => {
        queryAllFrom(root, sel).forEach((el) => {
          if (!seen.has(el)) {
            seen.add(el);
            out.push(el);
          }
        });
      };
      consider(documentElement);
      nodes.forEach(consider);
      consider(ticker);
      return out;
    },
    getElementById(id) {
      if (byId[id]) return byId[id];
      return queryFrom(documentElement, "#" + id);
    },
    addEventListener() {},
  };

  const store = {};
  global.window = global;
  global.document = document;
  Object.defineProperty(global, "location", {
    configurable: true,
    value: { hostname: "localhost", origin: "http://localhost", hash: "", href: "http://localhost/" },
  });
  global.localStorage = {
    getItem: (k) => (k in store ? store[k] : null),
    setItem: (k, v) => {
      store[k] = String(v);
    },
  };
  global.requestAnimationFrame = (fn) => setTimeout(fn, 0);
  return { document, byId, ticker };
}

function loadScript(rel) {
  const src = fs.readFileSync(path.join(SITE, rel), "utf8");
  vm.runInThisContext(src, { filename: rel });
}

function jsonResponse(obj, ok = true) {
  return {
    ok,
    status: ok ? 200 : 500,
    json: async () => obj,
    text: async () => JSON.stringify(obj),
  };
}

function sleep(ms) {
  return new Promise((r) => setTimeout(r, ms));
}

async function waitFor(pred, ms = 1500) {
  const start = Date.now();
  while (Date.now() - start < ms) {
    if (pred()) return;
    await sleep(20);
  }
  fail("timeout waiting for condition");
}

function chipText() {
  const el = document.querySelector(".dt-poolchip-val");
  return el ? String(el.textContent || "") : "";
}

async function testTickerSurvivesPoolThrow() {
  installDOM();
  const work = {
    ok: true,
    pool_hashrate_gh_s_delivered: 4.75,
    pool_hashrate_gh_s: 4.75,
    pool_hashrate_kind: "delivered_verified_shares_10m",
    workers_online: 32,
    miners: 32,
    tip_height: 683340,
  };
  global.fetch = async (url) => {
    const u = String(url);
    if (u.includes("disclosure-ticker.json")) {
      return jsonResponse({
        interval_ms: 6500,
        pool_poll_ms: 12000,
        slides: [{ kind: "hub", badge: "Research", title: "Pool", live_pool: true, href: "/reports/oss-cve/" }],
      });
    }
    if (u.includes("/api/work/stats")) return jsonResponse(work);
    if (u.includes("/api/pool/stats")) throw new Error("pool/stats network throw");
    if (u.includes("/api/status")) return jsonResponse({ version: "test", commit: "fa430b63" });
    return jsonResponse({}, false);
  };

  loadScript("assets/delivered-ghs.js");
  loadScript("assets/disclosure-ticker.js");
  await waitFor(() => chipText().includes("4.8 GH/s"));
  if (!chipText().includes("4.8 GH/s")) {
    fail("ticker dropped healthy delivered GH/s after pool/stats throw: " + chipText());
  }
}

async function testSameSnapshotFormat() {
  const env = installDOM();
  const snapshot = {
    ok: true,
    pool_hashrate_gh_s_delivered: 4.75,
    pool_hashrate_gh_s: 4.12,
    pool_hashrate_kind: "delivered_verified_shares_10m",
    workers_online: 32,
    miners: 32,
    tip_height: 683340,
    hashrate_hs: 4.75e9,
  };
  // Independent pool/stats or a later source would round to 4.1; consumers must keep 4.8
  // from the shared work/stats delivered snapshot.
  global.fetch = async (url) => {
    const u = String(url);
    if (u.includes("disclosure-ticker.json")) {
      return jsonResponse({
        interval_ms: 6500,
        pool_poll_ms: 12000,
        slides: [{ kind: "hub", badge: "Research", title: "Pool", live_pool: true, href: "/reports/oss-cve/" }],
      });
    }
    if (u.includes("ecosystem-coins.json")) {
      return jsonResponse({ coins: [{ id: "hmc", symbol: "HMC", name: "HackMe Coin", status: "live" }] });
    }
    if (u.includes("/api/work/stats")) return jsonResponse(snapshot);
    if (u.includes("/api/pool/stats")) {
      return jsonResponse({
        pool_hashrate_gh_s_delivered: 4.12,
        pool_hashrate_kind: "delivered_verified_shares_10m",
        miners: 32,
        tip_height: 683340,
      });
    }
    if (u.includes("global/metrics")) {
      return jsonResponse({
        chain: { tip_height: 683340, canonical_tip_height: 683340, tip_hash: "abc" },
        work: { ok: true, workers_online: 32 },
        network: { pool_hashrate_gh_s_delivered: 4.12 },
      });
    }
    if (u.includes("/api/status")) return jsonResponse({ version: "test", commit: "fa430b63" });
    return jsonResponse({}, false);
  };

  loadScript("assets/delivered-ghs.js");
  await window.HackMeDeliveredGHS.refresh();
  const sharedHeadline = window.HackMeDeliveredGHS.headline(window.HackMeDeliveredGHS.getWork());
  if (sharedHeadline !== "4.8 GH/s") fail("shared formatter want 4.8 GH/s, got " + sharedHeadline);

  loadScript("assets/disclosure-ticker.js");
  loadScript("assets/app.js");
  loadScript("assets/coins-page.js");
  loadScript("assets/explorer-lite.js");

  await waitFor(() => {
    const hero = env.byId["hero-live-hash"].textContent;
    const table = env.byId["pool-live-hash"].textContent;
    const share = env.byId["pool-live-diff"].textContent;
    const coins = String(env.byId["coins-live-stats"].innerHTML || env.byId["coins-live-stats"]._html || "");
    const news = env.byId["news-health-hashrate"].textContent;
    const explorer = env.byId["poolStatsSummary"].textContent;
    return (
      chipText().includes("4.8 GH/s") &&
      hero === "4.8 GH/s" &&
      table === "4.8 GH/s" &&
      share === "4.8 GH/s" &&
      coins.includes("4.8 GH/s") &&
      news === "4.8 GH/s" &&
      String(explorer).includes("4.8 GH/s")
    );
  });

  const hero = env.byId["hero-live-hash"].textContent;
  const table = env.byId["pool-live-hash"].textContent;
  const share = env.byId["pool-live-diff"].textContent;
  const coins = String(env.byId["coins-live-stats"].innerHTML || "");
  const news = env.byId["news-health-hashrate"].textContent;
  const explorer = env.byId["poolStatsSummary"].textContent;
  const workSum = env.byId["workStatsSummary"].textContent;
  const ticker = chipText();
  const shown = { ticker, hero, table, share, coins, news, explorer, workSum };
  for (const [k, v] of Object.entries(shown)) {
    if (!String(v).includes("4.8 GH/s")) fail(k + " did not format shared delivered snapshot as 4.8 GH/s: " + v);
    if (String(v).includes("4.1 GH/s") || String(v).includes("4.750") || String(v).includes("4.120")) {
      fail(k + " used a later independent snapshot or 3-decimal rounding: " + v);
    }
  }
}

async function testLeftoverPagesMatchDeliveredHeadline() {
  await testSameSnapshotFormat();
}

async function testFirstPaintHidesCachedDeviceGHS() {
  const env = installDOM();
  const stale = {
    hash: "12.8 GH/s",
    diff: "12.8 GH/s",
    workers: "32",
    height: "683340",
    reward: "0.100000 HMC",
    status: "online",
    ts: Date.now() - 60000,
  };
  global.localStorage.setItem("hackme.pool.stats.v1", JSON.stringify(stale));
  global.localStorage.setItem("hackme.pool.stats.v2", JSON.stringify(stale));
  env.byId["hero-live-hash"].textContent = "—";
  env.byId["pool-live-hash"].textContent = "—";
  env.byId["pool-live-diff"].textContent = "—";

  let releaseWork;
  const workGate = new Promise((resolve) => {
    releaseWork = resolve;
  });
  const work = {
    ok: true,
    pool_hashrate_gh_s_delivered: 4.75,
    pool_hashrate_gh_s: 4.75,
    pool_hashrate_kind: "delivered_verified_shares_10m",
    workers_online: 32,
    miners: 32,
    tip_height: 683340,
    hashrate_hs: 4.75e9,
  };
  global.fetch = async (url) => {
    const u = String(url);
    if (u.includes("disclosure-ticker.json")) {
      return jsonResponse({
        interval_ms: 6500,
        pool_poll_ms: 12000,
        slides: [{ kind: "hub", badge: "Research", title: "Pool", live_pool: true, href: "/reports/oss-cve/" }],
      });
    }
    if (u.includes("/api/work/stats")) {
      await workGate;
      return jsonResponse(work);
    }
    if (u.includes("/api/pool/stats")) {
      return jsonResponse({
        pool_hashrate_gh_s_delivered: 12.8,
        pool_hashrate_gh_s: 12.8,
        pool_hashrate_kind: "delivered_verified_shares_10m",
        miners: 32,
        tip_height: 683340,
      });
    }
    if (u.includes("global/metrics")) {
      return jsonResponse({
        chain: { tip_height: 683340, canonical_tip_height: 683340, tip_hash: "abc" },
        work: { ok: true, workers_online: 32 },
        network: { pool_hashrate_gh_s_delivered: 4.75 },
      });
    }
    if (u.includes("/api/status")) return jsonResponse({ version: "test", commit: "fa430b63" });
    return jsonResponse({}, false);
  };

  loadScript("assets/delivered-ghs.js");
  loadScript("assets/app.js");
  await sleep(40);
  const heroFirst = env.byId["hero-live-hash"].textContent;
  const tableFirst = env.byId["pool-live-hash"].textContent;
  const shareFirst = env.byId["pool-live-diff"].textContent;
  if (String(heroFirst).includes("12.8") || String(tableFirst).includes("12.8") || String(shareFirst).includes("12.8")) {
    fail("first paint headlined cached device/board GH/s: " + JSON.stringify({ heroFirst, tableFirst, shareFirst }));
  }
  if (heroFirst !== "—" || tableFirst !== "—" || shareFirst !== "—") {
    fail("first paint must hide GH/s until delivered is known: " + JSON.stringify({ heroFirst, tableFirst, shareFirst }));
  }
  releaseWork();
  await waitFor(() => {
    return (
      env.byId["hero-live-hash"].textContent === "4.8 GH/s" &&
      env.byId["pool-live-hash"].textContent === "4.8 GH/s" &&
      env.byId["pool-live-diff"].textContent === "4.8 GH/s"
    );
  });
}

async function testWorkStatsBoundaryBeatsPoolStats() {
  const env = installDOM();
  const work = {
    ok: true,
    pool_hashrate_gh_s_delivered: 4.26,
    pool_hashrate_gh_s: 4.26,
    pool_hashrate_kind: "delivered_verified_shares_10m",
    workers_online: 32,
    miners: 32,
    tip_height: 683340,
    hashrate_hs: 4.26e9,
  };
  global.fetch = async (url) => {
    const u = String(url);
    if (u.includes("disclosure-ticker.json")) {
      return jsonResponse({
        interval_ms: 6500,
        pool_poll_ms: 12000,
        slides: [{ kind: "hub", badge: "Research", title: "Pool", live_pool: true, href: "/reports/oss-cve/" }],
      });
    }
    if (u.includes("ecosystem-coins.json")) {
      return jsonResponse({ coins: [{ id: "hmc", symbol: "HMC", name: "HackMe Coin", status: "live" }] });
    }
    if (u.includes("/api/work/stats")) return jsonResponse(work);
    if (u.includes("/api/pool/stats")) {
      return jsonResponse({
        pool_hashrate_gh_s_delivered: 4.24,
        pool_hashrate_gh_s: 4.24,
        pool_hashrate_kind: "delivered_verified_shares_10m",
        miners: 32,
        workers: 32,
        tip_height: 683340,
        hashrate: 4.24e9,
      });
    }
    if (u.includes("global/metrics")) {
      return jsonResponse({
        chain: { tip_height: 683340, canonical_tip_height: 683340, tip_hash: "abc" },
        work: { ok: true, workers_online: 32 },
        network: { pool_hashrate_gh_s_delivered: 4.26 },
      });
    }
    if (u.includes("/api/status")) return jsonResponse({ version: "test", commit: "fa430b63" });
    return jsonResponse({}, false);
  };

  loadScript("assets/delivered-ghs.js");
  await window.HackMeDeliveredGHS.refresh();
  const sharedHeadline = window.HackMeDeliveredGHS.headline(window.HackMeDeliveredGHS.getWork());
  if (sharedHeadline !== "4.3 GH/s") fail("shared formatter want 4.3 GH/s from work/stats 4.26, got " + sharedHeadline);

  loadScript("assets/disclosure-ticker.js");
  loadScript("assets/app.js");
  loadScript("assets/coins-page.js");
  loadScript("assets/explorer-lite.js");

  await waitFor(() => {
    const hero = env.byId["hero-live-hash"].textContent;
    const table = env.byId["pool-live-hash"].textContent;
    const share = env.byId["pool-live-diff"].textContent;
    const coins = String(env.byId["coins-live-stats"].innerHTML || env.byId["coins-live-stats"]._html || "");
    const news = env.byId["news-health-hashrate"].textContent;
    const explorer = env.byId["poolStatsSummary"].textContent;
    return (
      chipText().includes("4.3 GH/s") &&
      hero === "4.3 GH/s" &&
      table === "4.3 GH/s" &&
      share === "4.3 GH/s" &&
      coins.includes("4.3 GH/s") &&
      news === "4.3 GH/s" &&
      String(explorer).includes("4.3 GH/s")
    );
  });

  const shown = {
    ticker: chipText(),
    hero: env.byId["hero-live-hash"].textContent,
    table: env.byId["pool-live-hash"].textContent,
    share: env.byId["pool-live-diff"].textContent,
    coins: String(env.byId["coins-live-stats"].innerHTML || ""),
    news: env.byId["news-health-hashrate"].textContent,
    explorer: env.byId["poolStatsSummary"].textContent,
    workSum: env.byId["workStatsSummary"].textContent,
  };
  for (const [k, v] of Object.entries(shown)) {
    if (!String(v).includes("4.3 GH/s")) fail(k + " did not headline work/stats 4.3 GH/s: " + v);
    if (String(v).includes("4.2 GH/s")) fail(k + " headlined pool/stats 4.2 GH/s instead of work/stats: " + v);
  }
}

async function testHomepageMinersPreferOnlineNotTrackedCount() {
  const env = installDOM();
  const work = {
    ok: true,
    pool_hashrate_gh_s_delivered: 4.5,
    pool_hashrate_gh_s: 4.5,
    pool_hashrate_kind: "delivered_verified_shares_10m",
    miners: 32,
    workers_count: 40,
    tip_height: 683340,
    hashrate_hs: 4.5e9,
    total_payout_hmc: 1.25,
  };
  global.fetch = async (url) => {
    const u = String(url);
    if (u.includes("disclosure-ticker.json")) {
      return jsonResponse({
        interval_ms: 6500,
        pool_poll_ms: 12000,
        slides: [{ kind: "hub", badge: "Research", title: "Pool", live_pool: true, href: "/reports/oss-cve/" }],
      });
    }
    if (u.includes("ecosystem-coins.json")) {
      return jsonResponse({ coins: [{ id: "hmc", symbol: "HMC", name: "HackMe Coin", status: "live" }] });
    }
    if (u.includes("/api/work/stats")) return jsonResponse(work);
    if (u.includes("/api/pool/stats")) {
      return jsonResponse({ miners: 32, workers: 40, tip_height: 683340 });
    }
    if (u.includes("global/metrics")) {
      return jsonResponse({
        chain: { tip_height: 683340, canonical_tip_height: 683340, tip_hash: "abc" },
        work: { ok: true, miners: 32, workers_count: 40 },
        network: { pool_hashrate_gh_s_delivered: 4.5, total_miners: 32 },
      });
    }
    if (u.includes("/api/status")) return jsonResponse({ version: "test", commit: "fa430b63" });
    return jsonResponse({}, false);
  };

  loadScript("assets/delivered-ghs.js");
  await window.HackMeDeliveredGHS.refresh();
  loadScript("assets/disclosure-ticker.js");
  loadScript("assets/app.js");
  loadScript("assets/explorer-lite.js");

  await waitFor(() => {
    const table = String(env.byId["pool-live-workers"].textContent || "");
    const hero = String(env.byId["hero-live-workers"].textContent || "");
    const workSum = String(env.byId["workStatsSummary"].textContent || "");
    return (table === "32" || table.includes("32")) && (hero.includes("32") || hero === "32") && workSum.includes("tracked IDs 40");
  });

  const table = String(env.byId["pool-live-workers"].textContent || "");
  const hero = String(env.byId["hero-live-workers"].textContent || "");
  const workSum = String(env.byId["workStatsSummary"].textContent || "");
  if (table.includes("40") || hero.includes("40")) {
    fail("homepage miner headline used tracked workers_count 40: table=" + table + " hero=" + hero);
  }
  if (!(table === "32" || table.includes("32"))) fail("homepage pool table miners want 32, got " + table);
  if (!hero.includes("32")) fail("homepage hero miners want 32, got " + hero);
  if (!workSum.includes("live 32")) fail("explorer-lite must keep live 32: " + workSum);
  if (!workSum.includes("tracked IDs 40")) fail("explorer-lite must label 40 as tracked IDs: " + workSum);
  if (workSum.includes("workers 40")) fail("explorer-lite still prints unlabeled workers 40: " + workSum);
}

(async () => {
  const mode = process.argv[2] || "all";
  if (mode === "throw" || mode === "all") await testTickerSurvivesPoolThrow();
  if (mode === "snapshot" || mode === "all") await testSameSnapshotFormat();
  if (mode === "leftover") await testLeftoverPagesMatchDeliveredHeadline();
  if (mode === "firstpaint") await testFirstPaintHidesCachedDeviceGHS();
  if (mode === "boundary") await testWorkStatsBoundaryBeatsPoolStats();
  if (mode === "miners" || mode === "all") await testHomepageMinersPreferOnlineNotTrackedCount();
  console.log("ok", mode);
  process.exit(0);
})().catch((err) => {
  console.error(err);
  process.exit(1);
});

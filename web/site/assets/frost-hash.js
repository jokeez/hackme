// Frost Hash '27 season ledger. Reads assets/season-frost-27.json and renders it.
// The file is hand-edited by the operator during the season; this page states plainly
// when it cannot read it rather than showing a confident empty ledger.
(function () {
  'use strict';
  var esc = function (v) {
    return String(v == null ? '' : v).replace(/[&<>"']/g, function (c) {
      return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c];
    });
  };
  var num = function (v) {
    var n = Number(v);
    return isFinite(n) ? n.toLocaleString('en-US', { maximumFractionDigits: 2 }) : '0';
  };
  var q = function (sel) { return document.querySelector(sel); };

  function fail(message) {
    var box = q('[data-fh-payouts]');
    if (box) box.innerHTML = '<p class="subtle">' + esc(message) + '</p>';
    var t = q('[data-fh-targets]');
    if (t) t.innerHTML = '<li class="ws-target"><a href="./index.html#winter-run"><span class="ws-target-entry">Target board unavailable — see the home page</span></a></li>';
    var e = q('[data-fh-envelopes]');
    if (e) e.innerHTML = '<p class="subtle">Envelope figures unavailable.</p>';
    var u = q('[data-fh-updated]');
    if (u) u.textContent = 'Could not load the season file';
  }

  // Dates live in the season file. The pages ship the same values as static text so
  // the ribbon still reads correctly with JS off or the fetch down, but when the file
  // loads it wins - otherwise moving the season means remembering four hand-written
  // strings across three pages, which is exactly how this drifted before.
  var WS_SHORT = {'01':'Jan','02':'Feb','03':'Mar','04':'Apr','05':'May','06':'Jun','07':'Jul','08':'Aug','09':'Sep','10':'Oct','11':'Nov','12':'Dec'};
  var WS_LONG = {'01':'January','02':'February','03':'March','04':'April','05':'May','06':'June','07':'July','08':'August','09':'September','10':'October','11':'November','12':'December'};
  function wsDatePart(iso, names) {
    var m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(String(iso || ''));
    if (!m || !names[m[2]]) return null;
    return String(Number(m[3])) + ' ' + names[m[2]];
  }
  function applySeasonDates(opens, closes) {
    var a = wsDatePart(opens, WS_SHORT), b = wsDatePart(closes, WS_SHORT);
    if (a && b) document.querySelectorAll('[data-ws-season-dates]').forEach(function (el) { el.textContent = a + ' \u2014 ' + b; });
    var c = wsDatePart(opens, WS_LONG), e = wsDatePart(closes, WS_LONG);
    if (c && e) document.querySelectorAll('[data-ws-season-range]').forEach(function (el) { el.textContent = c + ' \u2013 ' + e; });
  }

  function render(d) {
    var envelopes = Array.isArray(d.envelopes) ? d.envelopes : [];
    var targets = Array.isArray(d.targets) ? d.targets : [];
    var payouts = Array.isArray(d.payouts) ? d.payouts : [];

    applySeasonDates(d.opens, d.closes);
    var paid = envelopes.reduce(function (a, e) { return a + (Number(e.paid_hmc) || 0); }, 0);
    var ceiling = Number(d.ceiling_hmc) || 0;
    var paidEl = q('[data-fh-paid]');
    if (paidEl) paidEl.textContent = num(paid);
    var unitEl = document.querySelector('.ws-season-ceiling-unit');
    if (unitEl && ceiling) unitEl.textContent = 'HMC PAID OF ' + num(ceiling);
    var upd = q('[data-fh-updated]');
    if (upd) {
      // state is set by hand, so it goes stale the moment nobody edits it. The
      // dates cannot: once the season has opened, "Season opens 5 December" is
      // simply false, and it would have read that way all season. The calendar
      // wins over the field, and the field still decides the wording before the
      // season starts.
      var today = new Date().toISOString().slice(0, 10);
      var opens = String(d.opens || '');
      var closes = String(d.closes || '');
      var notYet = d.state === 'announced' && opens && today < opens;
      var over = closes && today > closes;
      if (notYet) {
        upd.textContent = 'Season opens ' + esc(opens) + ' · updated ' + esc(d.updated || '');
      } else if (over) {
        upd.textContent = 'Season closed ' + esc(closes) + ' · updated ' + esc(d.updated || '');
      } else if (closes) {
        upd.textContent = 'Season open · closes ' + esc(closes) + ' · updated ' + esc(d.updated || '');
      } else {
        upd.textContent = 'Updated ' + esc(d.updated || '');
      }
    }

    var box = q('[data-fh-envelopes]');
    if (box) {
      box.innerHTML = envelopes.map(function (e) {
        var b = Number(e.budget_hmc) || 0;
        var p = Number(e.paid_hmc) || 0;
        var pct = b > 0 ? Math.min(100, Math.round((p / b) * 100)) : 0;
        return '<article class="ws-envelope' + (e.featured ? ' ws-featured' : '') + '"><header><h3>' + esc(e.name) + '</h3>' +
          '<span class="ws-envelope-total">' + num(p) + ' / ' + num(b) + '</span></header>' +
          '<p class="ws-envelope-lead">' + esc(e.rate || '') + '</p>' +
          '<div class="fh-bar" role="img" aria-label="' + esc(e.name) + ': ' + num(p) + ' of ' + num(b) + ' HMC paid">' +
          '<span style="width:' + pct + '%"></span></div></article>';
      }).join('');
    }

    var list = q('[data-fh-targets]');
    if (list) {
      list.innerHTML = targets.map(function (t) {
        var fb = t.first_blood;
        // The price comes from the data, not from this file. It used to be a
        // hardcoded "100 HMC open", which would now contradict the season file:
        // targets are priced on how long our own nightly runs have failed to
        // crack them, so they are not all worth the same.
        var open = (typeof t.bounty_hmc === 'number' ? t.bounty_hmc : 100) + ' HMC open';
        var badge;
        if (fb === 'house') {
          // Found in house, so not open for a claim. Say that rather than
          // "taken", which would read as though a participant had it.
          badge = '<span class="ws-target-blood ws-claimed" title="' +
            esc(t.first_blood_note || 'Found in house before the season.') +
            '">found in house</span>';
        } else if (fb) {
          badge = '<span class="ws-target-blood ws-claimed">taken' + (fb.by ? ' · ' + esc(fb.by) : '') + '</span>';
        } else {
          badge = '<span class="ws-target-blood" title="' + esc(t.tier_note || '') + '">' + esc(open) + '</span>';
        }
        return '<li class="ws-target' + (fb ? ' ws-target-done' : '') + '">' +
          '<a href="https://github.com/' + esc(t.repo) + '" rel="noopener noreferrer nofollow" target="_blank">' +
          '<span class="ws-target-id">' + esc(t.id) + '</span>' +
          '<span class="ws-target-entry">' + esc(t.entry) + '</span>' +
          '<span class="ws-target-score" title="Queue score">score ' + esc(t.score) + '</span>' +
          badge + '</a></li>';
      }).join('');
    }

    var pay = q('[data-fh-payouts]');
    if (!pay) return;
    if (!payouts.length) {
      pay.innerHTML = '<p class="subtle">Nothing paid yet. Rows appear here as transfers are made, each with the transaction id that settled it.</p>';
      return;
    }
    pay.innerHTML = '<div class="table-wrap"><table class="fh-table"><thead><tr>' +
      '<th scope="col">Date</th><th scope="col">To</th><th scope="col">Envelope</th>' +
      '<th scope="col">For</th><th scope="col">HMC</th><th scope="col">Transaction</th>' +
      '</tr></thead><tbody>' +
      payouts.map(function (p) {
        var tx = p.tx ? '<a href="./explorer-lite.html?tx=' + encodeURIComponent(p.tx) + '"><code>' +
          esc(String(p.tx).slice(0, 16)) + '…</code></a>' : '<span class="subtle">pending</span>';
        return '<tr><td>' + esc(p.at || '') + '</td><td>' + esc(p.to || '') + '</td>' +
          '<td>' + esc(p.envelope || '') + '</td><td>' + esc(p.ref || '') + '</td>' +
          '<td>' + num(p.hmc) + '</td><td>' + tx + '</td></tr>';
      }).join('') + '</tbody></table></div>';
  }

  fetch('./assets/season-frost-27.json', { cache: 'no-store' })
    .then(function (r) { if (!r.ok) throw new Error('HTTP ' + r.status); return r.json(); })
    .then(render)
    .catch(function () { fail('Could not load the season file. Nothing here is current — try again, or read the rules on the home page.'); });
})();

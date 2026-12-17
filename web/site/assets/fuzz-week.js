// The server owns the promo window, so the page asks it rather than trusting the
// visitor's clock, and falls back to showing the form if the probe fails.
(function () {
  var form = document.getElementById("fw-form");
  var closed = document.getElementById("fw-closed");
  var closedMsg = document.getElementById("fw-closed-msg");
  var msg = document.getElementById("fw-msg");
  var btn = document.getElementById("fw-submit");
  var windowPill = document.getElementById("fw-window-pill");
  var windowNote = document.getElementById("fw-window-note");

  function say(state, text) {
    msg.textContent = text;
    msg.setAttribute("data-state", state);
  }

  // The deadline is defined in UTC and the page is written in English, so the date
  // is rendered in UTC with an explicit locale. Using the visitor's zone would show
  // "1 December" to anyone east of UTC, and their language on an English page.
  function fmtClose(deadline) {
    try {
      return new Date(deadline).toLocaleDateString("en-GB", {
        month: "long", day: "numeric", timeZone: "UTC"
      });
    } catch (e) { return null; }
  }

  fetch("/api/fuzz-week/status", { headers: { Accept: "application/json" } })
    .then(function (r) { return r.ok ? r.json() : null; })
    .then(function (s) {
      if (!s) return;
      var close = s.deadline ? fmtClose(s.deadline) : null;
      if (close) {
        if (windowPill) windowPill.textContent = "Open through " + close;
        if (windowNote) windowNote.textContent = "Registration closes " + close;
      }
      if (s.open === false) {
        form.style.display = "none";
        closed.style.display = "block";
        // Do not keep advertising an open window once it has shut.
        if (windowPill) {
          windowPill.textContent = s.state === "not_open_yet"
            ? "Opens 23 November"
            : "Registration closed";
        }
        if (s.state === "not_open_yet") {
          closedMsg.textContent = "Free Fuzz Week has not opened yet.";
        }
      }
    })
    .catch(function () { /* leave the form usable rather than block on a probe */ });

  form.addEventListener("submit", function (ev) {
    ev.preventDefault();
    var required = [
      ["fw-repo", "Please paste a link to the repository."],
      ["fw-campaign", "Please give the campaign id — place the campaign at Orders first."],
      ["fw-wallet", "Please give an HMC wallet so a prize can be paid."],
      ["fw-contact", "Please leave a contact so we can reply."]
    ];
    for (var i = 0; i < required.length; i++) {
      if (!document.getElementById(required[i][0]).value.trim()) {
        say("err", required[i][1]);
        return;
      }
    }

    var body = new URLSearchParams(new FormData(form));
    btn.disabled = true;
    say("info", "Sending…");

    fetch("/api/fuzz-week/submit", {
      method: "POST",
      headers: { "Content-Type": "application/x-www-form-urlencoded" },
      body: body.toString()
    })
      .then(function (r) { return r.json().then(function (j) { return { status: r.status, json: j }; }); })
      .then(function (res) {
        var j = res.json || {};
        if (j.ok) {
          say("ok", j.message || "Got it — we will be in touch.");
          if (j.status !== "duplicate") form.reset();
        } else {
          say("err", j.error || j.message || "Could not send the registration. Please try again.");
        }
      })
      .catch(function () {
        say("err", "Network error — nothing was sent. Please try again, or write to support@hackme.tech.");
      })
      .then(function () { btn.disabled = false; });
  });
})();

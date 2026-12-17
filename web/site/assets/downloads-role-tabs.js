(function () {
  const tabs = Array.from(document.querySelectorAll("[data-role-tab]"));
  const panels = Array.from(document.querySelectorAll("[data-role-panel]"));
  function syncMirrors() {
    document.querySelectorAll("[data-mirror]").forEach((el) => {
      const src = document.getElementById(el.getAttribute("data-mirror"));
      if (src && src.getAttribute("href") && src.getAttribute("href") !== "#") {
        el.href = src.href;
      }
    });
  }
  function select(role) {
    tabs.forEach((t) => {
      const on = t.getAttribute("data-role-tab") === role;
      t.classList.toggle("is-active", on);
      t.setAttribute("aria-selected", on ? "true" : "false");
    });
    panels.forEach((p) => {
      p.classList.toggle("is-visible", p.getAttribute("data-role-panel") === role);
    });
    syncMirrors();
  }
  tabs.forEach((t) => t.addEventListener("click", () => select(t.getAttribute("data-role-tab"))));
  window.addEventListener("load", syncMirrors);
  setTimeout(syncMirrors, 400);
  setTimeout(syncMirrors, 1200);
})();

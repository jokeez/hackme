(function () {
  const tabs = Array.from(document.querySelectorAll("[data-role-tab]"));
  const line = document.getElementById("dl-role-line");
  const copy = {
    miner: "Public pool miner. Dig and PoH on the same node.",
    orders: "B2B Dig/Hunt node. No pool miner. Settings stay in your home directory.",
  };
  function select(role) {
    tabs.forEach((t) => {
      const on = t.getAttribute("data-role-tab") === role;
      t.classList.toggle("is-active", on);
      t.setAttribute("aria-selected", on ? "true" : "false");
    });
    if (line) line.textContent = copy[role] || copy.miner;
    document.dispatchEvent(new CustomEvent("hackme-role", { detail: role }));
  }
  tabs.forEach((t) => t.addEventListener("click", () => select(t.getAttribute("data-role-tab"))));
})();

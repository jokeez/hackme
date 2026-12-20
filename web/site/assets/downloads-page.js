(function () {
  const main = document.getElementById("dl-split-main");
  const toggle = document.getElementById("dl-split-toggle");
  const menu = document.getElementById("dl-split-menu");
  const sha = document.getElementById("dl-file-sha");
  const cmd = document.getElementById("dl-file-cmd");
  const copyBtn = document.getElementById("dl-file-copy");
  if (!main || !toggle || !menu || !sha || !cmd || !copyBtn) return;

  const hrefOf = (id) => {
    const el = document.getElementById(id);
    const href = el && el.getAttribute("href");
    return href && href !== "#" ? href : "";
  };

  let role = "miner";
  let artifact = detectDefault();

  function detectDefault() {
    const ua = navigator.userAgent || "";
    const plat = navigator.userAgentData && navigator.userAgentData.platform
      ? navigator.userAgentData.platform
      : navigator.platform || "";
    if (/Win/i.test(plat) || /Windows/i.test(ua)) return "win";
    return "deb";
  }

  function commandFor(id) {
    const orders = role === "orders";
    if (id === "win") {
      return orders
        ? "Start menu → HackMe Orders"
        : "Start menu → HackMe Miner";
    }
    if (id === "win-zip") {
      return orders
        ? "start_hackme_orders.bat"
        : "start_hackme_miner.bat";
    }
    if (id === "deb") {
      return orders
        ? "sudo apt install ./hackme-node_0.1.0-rc20_amd64.deb && bash /opt/hackme/start_hackme_orders.sh"
        : "sudo apt install ./hackme-node_0.1.0-rc20_amd64.deb && bash /opt/hackme/start_hackme_miner.sh";
    }
    if (id === "rpm") {
      return orders
        ? "sudo dnf install ./hackme-node-0.1.0-rc20.x86_64.rpm && bash /opt/hackme/start_hackme_orders.sh"
        : "sudo dnf install ./hackme-node-0.1.0-rc20.x86_64.rpm && bash /opt/hackme/start_hackme_miner.sh";
    }
    if (id === "arch") {
      return orders
        ? "sudo pacman -U hackme-node-0.1.0-rc20-x86_64.pkg.tar.zst && bash /opt/hackme/start_hackme_orders.sh"
        : "sudo pacman -U hackme-node-0.1.0-rc20-x86_64.pkg.tar.zst && bash /opt/hackme/start_hackme_miner.sh";
    }
    if (id === "tar") {
      return orders
        ? "tar -xzf hackme_0.1.0-rc20_linux.tar.gz && cd linux && bash start_hackme_orders.sh"
        : "tar -xzf hackme_0.1.0-rc20_linux.tar.gz && cd linux && bash start_hackme_miner.sh";
    }
    if (id === "iso") {
      return "sha256sum -c SHA256SUMS-iso.txt";
    }
    if (id === "docker") {
      return orders
        ? "docker run -d --name hackme-orders --network host -e HACKME_PROFILE=orders -e HACKME_PORT=8081 -v hackme-orders:/state localhost/hackme-miner:0.1.0-rc20"
        : "docker run -d --name hackme --restart unless-stopped --network host --gpus all -v hackme-state:/state localhost/hackme-miner:0.1.0-rc20";
    }
    return "";
  }

  const labels = {
    win: "Download for Windows (.exe)",
    "win-zip": "Download Portable ZIP",
    deb: "Download for Linux (.deb)",
    rpm: "Download for Linux (.rpm)",
    arch: "Download for Arch",
    tar: "Download Linux tarball",
    iso: "Download Bootable ISO",
    docker: "Build Docker locally",
  };

  const sources = {
    win: "download-win",
    "win-zip": "download-win-zip",
    deb: "download-linux-deb",
    rpm: "download-linux-rpm",
    arch: "download-linux-arch",
    tar: "download-linux",
    iso: "download-iso",
  };

  function render() {
    main.textContent = labels[artifact] || labels.deb;
    const sourceId = sources[artifact];
    const href = sourceId ? hrefOf(sourceId) : "";
    if (artifact === "docker") {
      main.href = "https://github.com/jokeez/hackme/blob/main/docs/LINUX_PACKAGES.md#docker-miner";
      main.target = "_blank";
      main.rel = "noreferrer";
    } else if (href) {
      main.href = href;
      if (href.startsWith("http")) {
        main.target = "_blank";
        main.rel = "noreferrer";
      } else {
        main.removeAttribute("target");
        main.removeAttribute("rel");
      }
    } else {
      main.href = "#";
    }
    const iso = artifact === "iso";
    const shaHref = iso ? hrefOf("download-iso-sha") : hrefOf("download-sha");
    sha.href = shaHref || (iso ? "#download-iso-sha-card" : "#download-sha");
    sha.textContent = iso ? "SHA256SUMS (ISO)" : "SHA256SUMS";
    cmd.textContent = commandFor(artifact);
    menu.querySelectorAll("[data-artifact]").forEach((btn) => {
      const id = btn.getAttribute("data-artifact");
      const on = id === artifact;
      btn.setAttribute("aria-selected", on ? "true" : "false");
      btn.parentElement.hidden = on;
    });
  }

  function closeMenu() {
    menu.hidden = true;
    toggle.setAttribute("aria-expanded", "false");
  }

  toggle.addEventListener("click", () => {
    const open = menu.hidden;
    menu.hidden = !open;
    toggle.setAttribute("aria-expanded", open ? "true" : "false");
  });
  menu.addEventListener("click", (ev) => {
    const btn = ev.target.closest("[data-artifact]");
    if (!btn) return;
    artifact = btn.getAttribute("data-artifact");
    closeMenu();
    render();
  });
  document.addEventListener("click", (ev) => {
    if (!menu.hidden && !ev.target.closest(".dl-split")) closeMenu();
  });
  document.addEventListener("keydown", (ev) => {
    if (ev.key === "Escape") closeMenu();
  });
  document.addEventListener("hackme-role", (ev) => {
    role = ev.detail === "orders" ? "orders" : "miner";
    render();
  });
  copyBtn.addEventListener("click", async () => {
    const text = cmd.textContent || "";
    try {
      await navigator.clipboard.writeText(text);
      copyBtn.textContent = "Copied";
    } catch (_) {
      copyBtn.textContent = "Copy failed";
    }
    setTimeout(() => { copyBtn.textContent = "Copy"; }, 1400);
  });

  const notes = document.getElementById("dl-notes");
  const notesOpen = document.getElementById("dl-notes-open");
  const notesClose = document.getElementById("dl-notes-close");
  const notesBody = document.getElementById("dl-notes-body");
  async function loadNotes() {
    if (!notesBody || notesBody.dataset.loaded === "1") return;
    try {
      const indexRes = await fetch("./assets/news-display-index.json", { cache: "no-store" });
      if (!indexRes.ok) throw new Error("notes");
      const index = await indexRes.json();
      const chunks = Array.isArray(index.chunks) ? index.chunks : [];
      const parts = await Promise.all(chunks.map(async (path) => {
        const res = await fetch(path, { cache: "no-store" });
        if (!res.ok) throw new Error("notes");
        const data = await res.json();
        return Array.isArray(data.items) ? data.items : [];
      }));
      const items = parts.flat();
      notesBody.replaceChildren();
      items.forEach((item) => {
        const article = document.createElement("article");
        article.className = "dl-notes-item";
        const time = document.createElement("time");
        time.textContent = item.date || "";
        const title = document.createElement("h3");
        title.textContent = item.title || "";
        const summary = document.createElement("p");
        summary.textContent = item.summary || "";
        article.append(time, title, summary);
        notesBody.append(article);
      });
      notesBody.dataset.loaded = "1";
    } catch (_) {
      notesBody.textContent = "Release notes could not be loaded. Open the News page.";
    }
  }
  if (notes && notesOpen) {
    notesOpen.addEventListener("click", () => {
      loadNotes();
      if (typeof notes.showModal === "function") notes.showModal();
      else notes.setAttribute("open", "");
    });
  }
  if (notes && notesClose) notesClose.addEventListener("click", () => notes.close());

  function syncMirrors() {
    document.querySelectorAll("[data-mirror]").forEach((el) => {
      const src = document.getElementById(el.getAttribute("data-mirror"));
      if (src && src.getAttribute("href") && src.getAttribute("href") !== "#") {
        el.href = src.href;
      }
    });
  }
  render();
  syncMirrors();
  window.addEventListener("load", () => { render(); syncMirrors(); });
  setTimeout(() => { render(); syncMirrors(); }, 400);
})();

(function () {
  const winCmd = document.getElementById("dl-win-cmd");
  const linuxCmd = document.getElementById("dl-linux-cmd");
  const dockerCmd = document.getElementById("dl-docker-cmd");
  const dockerNote = document.getElementById("dl-docker-note");
  if (!winCmd || !linuxCmd || !dockerCmd) return;

  let role = "miner";
  let linuxPkg = "deb";

  const linuxStart = {
    miner: {
      deb: "sudo apt install ./hackme-node_0.1.0-rc20_amd64.deb && bash /opt/hackme/start_hackme_miner.sh",
      rpm: "sudo dnf install ./hackme-node-0.1.0-rc20.x86_64.rpm && bash /opt/hackme/start_hackme_miner.sh",
      arch: "sudo pacman -U hackme-node-0.1.0-rc20-x86_64.pkg.tar.zst && bash /opt/hackme/start_hackme_miner.sh",
      tar: "tar -xzf hackme_0.1.0-rc20_linux.tar.gz && cd linux && bash start_hackme_miner.sh",
    },
    orders: {
      deb: "sudo apt install ./hackme-node_0.1.0-rc20_amd64.deb && bash /opt/hackme/start_hackme_orders.sh",
      rpm: "sudo dnf install ./hackme-node-0.1.0-rc20.x86_64.rpm && bash /opt/hackme/start_hackme_orders.sh",
      arch: "sudo pacman -U hackme-node-0.1.0-rc20-x86_64.pkg.tar.zst && bash /opt/hackme/start_hackme_orders.sh",
      tar: "tar -xzf hackme_0.1.0-rc20_linux.tar.gz && cd linux && bash start_hackme_orders.sh",
    },
  };

  function commands() {
    const orders = role === "orders";
    winCmd.textContent = orders
      ? 'cd /d "%LOCALAPPDATA%\\HackMe" && start_hackme_orders.bat'
      : 'cd /d "%LOCALAPPDATA%\\HackMe" && start_hackme_miner.bat';
    linuxCmd.textContent = linuxStart[orders ? "orders" : "miner"][linuxPkg] || linuxStart.miner.deb;
    dockerCmd.textContent = orders
      ? "docker run -d --name hackme-orders --restart unless-stopped --stop-timeout 60 --network host -e HACKME_PROFILE=orders -e HACKME_PORT=8081 -v hackme-orders:/state localhost/hackme-miner:0.1.0-rc20"
      : "docker run -d --name hackme --restart unless-stopped --stop-timeout 60 --network host --gpus all -v hackme-state:/state localhost/hackme-miner:0.1.0-rc20";
    if (dockerNote) {
      dockerNote.textContent = orders
        ? "Orders dashboard: http://127.0.0.1:8081/#orders. Volume hackme-orders holds the wallet key."
        : "Miner dashboard: http://127.0.0.1:8080. Drop --gpus all for CPU-only.";
    }
  }

  function hrefOf(id) {
    const el = document.getElementById(id);
    const href = el && el.getAttribute("href");
    return href && href !== "#" ? href : "";
  }

  function syncSha() {
    const sha = hrefOf("download-sha");
    ["download-sha-win", "download-sha-linux"].forEach((id) => {
      const el = document.getElementById(id);
      if (el && sha) el.href = sha;
    });
  }

  function syncMirrors() {
    document.querySelectorAll("[data-mirror]").forEach((el) => {
      const src = document.getElementById(el.getAttribute("data-mirror"));
      if (src && src.getAttribute("href") && src.getAttribute("href") !== "#") {
        el.href = src.href;
      }
    });
    syncSha();
  }

  document.querySelectorAll("[data-linux-pkg]").forEach((el) => {
    el.addEventListener("click", () => {
      linuxPkg = el.getAttribute("data-linux-pkg") || "deb";
      commands();
    });
  });

  document.querySelectorAll("[data-copy]").forEach((btn) => {
    btn.addEventListener("click", async () => {
      const src = document.getElementById(btn.getAttribute("data-copy"));
      const text = src ? src.textContent || "" : "";
      let copied = false;
      try {
        await navigator.clipboard.writeText(text);
        copied = true;
      } catch (_) {
        const area = document.createElement("textarea");
        area.value = text;
        area.setAttribute("readonly", "");
        area.style.position = "fixed";
        area.style.left = "-9999px";
        document.body.appendChild(area);
        area.select();
        copied = document.execCommand("copy");
        area.remove();
      }
      btn.textContent = copied ? "Copied" : "Copy failed";
      setTimeout(() => { btn.textContent = "Copy"; }, 1400);
    });
  });

  function applyRoleSections() {
    const miner = role !== "orders";
    const token = document.getElementById("pool-token");
    const jump = document.getElementById("dl-jump-token");
    const note = document.getElementById("dl-linux-token-note");
    if (token) token.hidden = !miner;
    if (jump) jump.hidden = !miner;
    if (note) note.hidden = !miner;
  }

  document.addEventListener("hackme-role", (ev) => {
    role = ev.detail === "orders" ? "orders" : "miner";
    commands();
    applyRoleSections();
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

  function detectOS() {
    const ua = navigator.userAgent || "";
    const platform = navigator.platform || "";
    if (/Android/i.test(ua)) return "";
    if (/Windows/i.test(ua) || /Win/i.test(platform)) return "windows";
    if (/Mac|iPhone|iPad|iPod/i.test(ua) || /Mac/i.test(platform)) return "mac";
    if (/Linux|X11/i.test(ua) || /Linux/i.test(platform)) return "linux";
    return "";
  }

  function markPrimary(el) {
    if (!el) return;
    el.classList.remove("btn-secondary");
    el.classList.add("btn-primary");
  }

  function applyDetectedOS() {
    const os = detectOS();
    const hint = document.getElementById("dl-os-hint");
    const note = document.getElementById("dl-os-note");
    const grid = document.getElementById("hackme-os");
    document.querySelectorAll("[data-os-card]").forEach((card) => {
      card.classList.remove("is-yours");
      const badge = card.querySelector(".dl-yours");
      if (badge) badge.remove();
    });
    ["download-win", "download-linux-deb", "download-iso", "download-linux-docker-tar"].forEach((id) => {
      const el = document.getElementById(id);
      if (!el) return;
      el.classList.remove("btn-primary");
      el.classList.add("btn-secondary");
    });
    if (os === "windows" || os === "linux") {
      const card = document.querySelector('[data-os-card="' + os + '"]');
      if (card && grid) {
        card.classList.add("is-yours");
        const title = card.querySelector("h2");
        if (title && !title.querySelector(".dl-yours")) {
          const badge = document.createElement("span");
          badge.className = "dl-yours";
          badge.textContent = "This computer";
          title.appendChild(badge);
        }
        grid.insertBefore(card, grid.firstChild);
      }
      markPrimary(document.getElementById(os === "windows" ? "download-win" : "download-linux-deb"));
      if (hint) {
        hint.textContent = os === "windows"
          ? "This computer looks like Windows. The blue button is the Setup installer."
          : "This computer looks like Linux. The blue button is the .deb package.";
      }
    } else if (os === "mac") {
      if (hint) hint.textContent = "This computer looks like macOS, which is not a supported install platform.";
      if (note) note.textContent = "macOS is not a supported install platform. Use Windows, Linux, the ISO, or Docker on a supported machine.";
    } else if (hint) {
      hint.textContent = "Choose the installer for this computer. ISO and Docker stay available below.";
    }
  }

  function openDownloadsInNewTab() {
    [
      "download-win", "download-win-zip", "download-win-gh",
      "download-linux-deb", "download-linux-rpm", "download-linux-arch", "download-linux", "download-linux-gh",
      "download-iso", "download-iso-gh", "download-iso-sha",
      "download-linux-docker-tar", "download-sha", "download-sha-gh",
      "download-fuzzing-win", "download-fuzzing-build-win", "download-fuzzing-linux", "download-fuzzing-build-linux",
      "download-manifest", "download-buildinfo", "download-iso-sha-card", "download-latest-json",
    ].forEach((id) => {
      const el = document.getElementById(id);
      if (!el) return;
      el.target = "_blank";
      el.rel = "noreferrer";
    });
  }

  function openHashTarget() {
    const id = decodeURIComponent((location.hash || "").slice(1));
    if (!id) return;
    const target = document.getElementById(id);
    if (!target) return;
    const more = document.getElementById("more");
    if (more && (target === more || more.contains(target))) more.open = true;
    const details = target.closest("details");
    if (details) details.open = true;
    if (id === "local-node" || id === "fuzzing-client") {
      const tab = document.querySelector('[data-role-tab="orders"]');
      if (tab && tab.getAttribute("aria-selected") !== "true") tab.click();
    }
    target.scrollIntoView({ block: "start" });
  }

  commands();
  applyRoleSections();
  applyDetectedOS();
  syncMirrors();
  openDownloadsInNewTab();
  openHashTarget();
  window.addEventListener("hashchange", openHashTarget);
  window.addEventListener("load", () => {
    syncMirrors();
    openDownloadsInNewTab();
  });
  setTimeout(() => {
    syncMirrors();
    openDownloadsInNewTab();
  }, 400);
})();

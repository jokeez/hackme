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

  document.addEventListener("hackme-role", (ev) => {
    role = ev.detail === "orders" ? "orders" : "miner";
    commands();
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

  commands();
  syncMirrors();
  openDownloadsInNewTab();
  window.addEventListener("load", () => {
    syncMirrors();
    openDownloadsInNewTab();
  });
  setTimeout(() => {
    syncMirrors();
    openDownloadsInNewTab();
  }, 400);
})();

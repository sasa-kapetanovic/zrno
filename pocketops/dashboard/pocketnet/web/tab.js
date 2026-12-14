"use strict";
// PocketNet tab: "Devices" (this file) and "Tools" (tools.js, loaded on
// first use). Loaded by the core UI (app.js) via window.zrno.
(() => {
  const { esc, ip, mac, getJSON, ssid, isPrivate } = window.zrno;
  const sec = document.getElementById("net");
  sec.innerHTML = `
    <div class="seg" id="net-views">
      <button type="button" data-view="devices">Devices</button><button type="button" data-view="tools">Tools</button>
    </div>
    <div id="net-v-devices">
    <article class="card">
      <div class="toolbar">
        <select id="net-net" title="network"></select>
        <button id="net-rename" type="button" title="Name this network">✎</button>
        <button id="net-scan" type="button">Scan network</button>
        <label class="net-chk"><input type="checkbox" id="net-ports" checked> check common ports</label>
      </div>
      <div class="net-status desc" id="net-status"></div>
      <div class="net-bar" id="net-barbox"><i id="net-bar"></i></div>
      <table id="net-table"></table>
      <p class="desc net-note">Scans only the network the Pi is on (at most 254 addresses), only when you press the button.
        "Online" means it answered within the last ~30 s. Port check tries <span id="net-portlist"></span>.
        Tap ✎ to name a device or network, tap an IP to ping it.</p>
    </article>
    <article class="card">
      <h2>Changes <span class="desc" id="net-keep"></span></h2>
      <table id="net-events"></table>
      <div class="net-pager" id="net-pager" hidden>
        <button type="button" id="net-newer" title="newer changes">‹</button>
        <span id="net-pages"></span>
        <button type="button" id="net-older" title="older changes">›</button>
      </div>
      <p class="desc net-pageinfo" id="net-page"></p>
    </article>
    </div>
    <div id="net-v-tools" hidden></div>`;

  const $ = (s) => sec.querySelector(s);
  const XH = { "X-Zrno": "1" };
  let nets = { current: "", networks: [] }, selected = "", data = null, timer = null;
  const http = { 80: "http", 8080: "http", 8123: "http", 5000: "http", 443: "https", 8443: "https" };
  const phaseText = {
    sweep: "looking for devices", wait: "waiting for answers", names: "resolving names",
    ports: "checking ports", save: "saving",
  };
  const evText = {
    new: ["new device", "warn"], joined: ["joined", "ok"], left: ["left", ""], ip: ["new IP", ""],
    port_open: ["port opened", "warn"], port_closed: ["port closed", ""],
  };

  function ago(t) {
    const s = Math.max(0, Math.round(Date.now() / 1000 - t));
    return s < 60 ? `${s}s ago` : s < 3600 ? `${Math.round(s / 60)}m ago`
      : s < 86400 ? `${Math.round(s / 3600)}h ago` : `${Math.round(s / 86400)}d ago`;
  }
  const hm = { hour: "2-digit", minute: "2-digit" };
  const when = (t) => {
    const d = new Date(t * 1000);
    return Date.now() / 1000 - t < 86400 ? d.toLocaleTimeString([], hm)
      : d.toLocaleDateString([], { day: "numeric", month: "short" }) + " " + d.toLocaleTimeString([], hm);
  };
  // privacy mode: names and labels often contain people's names ("Ana's iPhone")
  const priv = (d, text) => (isPrivate() && text && !d.self ? `host-${d.ip.split(".").pop()}` : text);
  const netName = (n) => n.label || ssid(n.ssid) || (isPrivate() ? "network" : n.subnet);

  // ---- networks ----
  async function loadNetworks() {
    try { nets = await getJSON("api/net/networks"); } catch { return; }
    if (!selected || !nets.networks.some((n) => n.id === selected)) {
      selected = nets.networks.some((n) => n.id === nets.current) ? nets.current : nets.networks[0]?.id || "";
    }
    $("#net-keep").textContent = `· last ${nets.keepDays} days`;
    renderNetworks();
  }
  function renderNetworks() {
    const sel = $("#net-net");
    sel.innerHTML = nets.networks.length
      ? nets.networks.map((n) => `<option value="${esc(n.id)}">${esc(netName(n))}${n.id === nets.current ? " · here" : ""}
          (${n.online}/${n.devices})</option>`).join("")
      : `<option value="">no networks yet — scan one</option>`;
    sel.value = selected;
    $("#net-rename").disabled = !selected;
  }
  $("#net-net").onchange = (e) => { selected = e.target.value; evOffset = 0; load(); };
  $("#net-newer").onclick = () => { evOffset = Math.max(0, evOffset - PAGE); loadEvents(); };
  $("#net-older").onclick = () => { evOffset += PAGE; loadEvents(); };
  $("#net-pages").onclick = (e) => {
    const n = +e.target.dataset.page;
    if (n) { evOffset = (n - 1) * PAGE; loadEvents(); }
  };

  async function label(kind, id, current) {
    const v = prompt(kind === "network" ? "Name this network (e.g. Office)" : "Name this device (e.g. Printer)", current || "");
    if (v === null) return;
    const r = await fetch("api/net/label", {
      method: "POST", headers: { ...XH, "Content-Type": "application/json" },
      body: JSON.stringify({ kind, id, label: v }),
    });
    if (!r.ok) { alert((await r.text()).trim()); return; }
    await loadNetworks();
    load();
  }
  $("#net-rename").onclick = () => {
    const n = nets.networks.find((x) => x.id === selected);
    if (n) label("network", n.id, n.label);
  };

  // ---- devices ----
  function render() {
    const s = data;
    if (!s) return;
    const p = s.progress, last = s.lastScan;
    const btn = $("#net-scan");
    btn.disabled = p.running;
    btn.textContent = p.running ? "Scanning…" : "Scan network";
    $("#net-portlist").textContent = (s.portList || []).map((x) => x.port).join(", ");

    const pct = p.running && p.total ? Math.min(100, (100 * p.done) / p.total) : p.running ? 100 : 0;
    $("#net-barbox").classList.toggle("on", p.running);
    $("#net-bar").style.width = pct + "%";

    const online = s.devices.filter((d) => d.online).length;
    const here = selected && selected === nets.current;
    $("#net-status").innerHTML = p.running
      ? `${esc(phaseText[p.phase] || p.phase)}${p.total ? ` · ${p.done}/${p.total}` : ""}`
      : p.error
        ? `<span class="bad-text">${esc(p.error)}</span>`
        : last
          ? `${online} online · ${s.devices.length} known · scanned ${ago(last.finished)} (${last.finished - last.started}s)`
            + (here ? "" : ' · <span class="warn-text">not the network the Pi is on now</span>')
          : "not scanned yet";

    // "new" = first seen in the latest scan, but not on the very first scan of a network
    const firstScan = last && s.devices.every((d) => d.firstSeen >= last.started);
    const rows = s.devices.map((d) => {
      const isNew = last && !firstScan && !d.self && d.firstSeen >= last.started;
      const tags = [
        d.self && '<span class="net-tag self">this Pi</span>',
        d.gateway && '<span class="net-tag gw">router</span>',
        isNew && '<span class="net-tag new">new</span>',
        d.randomMac && '<span class="net-tag">private MAC</span>',
      ].filter(Boolean).join(" ");
      const title = priv(d, d.label) || priv(d, d.name) || d.vendor || (d.randomMac ? "phone / laptop?" : "unknown");
      const sub = [d.label && priv(d, d.name), d.vendor !== title && d.vendor].filter(Boolean).join(" · ");
      const ports = d.ports == null ? '<span class="desc">—</span>'
        : d.ports.length === 0 ? '<span class="desc">none open</span>'
          : d.ports.map((x) => {
            // product = what the port said it is (Server header / greeting);
            // service = what that port number usually is
            const lbl = x.product
              ? `<b>${x.port}</b> <span class="net-prod">${esc(x.product)}</span>`
              : `<b>${x.port}</b> ${esc(x.service)}`;
            // raw banners can carry hostnames: hidden in privacy mode
            const tip = esc(x.banner && !isPrivate() ? `${x.service}: ${x.banner}` : x.service);
            return http[x.port] && !isPrivate() && d.online
              ? `<a class="net-port" title="${tip}" href="${http[x.port]}://${esc(d.ip)}:${x.port}/" target="_blank" rel="noopener">${lbl}</a>`
              : `<span class="net-port" title="${tip}">${lbl}</span>`;
          }).join("");
      return `<tr class="${d.online ? "" : "net-off"}">
        <td><span class="badge ${d.online ? "ok" : ""}"></span>${esc(title)}
          <button class="net-edit" type="button" data-id="${esc(d.id)}" title="Name this device">✎</button> ${tags}
          <div class="desc">${esc(sub)}</div></td>
        <td class="mono"><button class="net-ip" type="button" data-ip="${esc(d.ip)}" title="Ping, trace … this device">${esc(ip(d.ip))}</button></td>
        <td class="mono hide-sm">${esc(mac(d.mac))}</td>
        <td><div class="net-ports">${d.self ? '<span class="desc">—</span>' : ports}</div></td>
        <td class="desc hide-sm">${d.online ? "online" : "seen " + ago(d.lastSeen)}</td></tr>`;
    }).join("");
    $("#net-table").innerHTML = rows
      ? `<tr><th>Device</th><th>IP</th><th class="hide-sm">MAC</th><th>Open ports</th><th class="hide-sm">Seen</th></tr>${rows}`
      : "";
    $("#net-table").querySelectorAll(".net-ip").forEach((b) => {
      b.onclick = async () => { await view("tools"); window.zrnoNetTools.open(b.dataset.ip); };
    });
    $("#net-table").querySelectorAll(".net-edit").forEach((b) => {
      const d = s.devices.find((x) => x.id === b.dataset.id);
      b.onclick = () => label("device", d.id, d.label);
    });

    clearTimeout(timer);
    if (p.running) timer = setTimeout(poll, 1000);
  }

  // pageList(6, 12) → [1, 0, 5, 6, 7, 0, 12]: up to 7 pages all, otherwise
  // first, last and the pages around the current one; 0 = a gap ("…").
  // narrow (phones): without the neighbours, which ‹ › already reach:
  // [1, 0, 6, 0, 12].
  function pageList(cur, pages, narrow = false) {
    if (pages <= (narrow ? 5 : 7)) return Array.from({ length: pages }, (_, i) => i + 1); // all fit
    const near = narrow ? [cur] : [cur - 1, cur, cur + 1];
    const want = new Set([1, pages, ...near].filter((n) => n >= 1 && n <= pages));
    const out = [];
    let prev = 0;
    for (const n of [...want].sort((a, b) => a - b)) {
      if (n - prev === 2) out.push(n - 1); // a gap of one page: show it, not "…"
      else if (n - prev > 2) out.push(0);
      out.push(n);
      prev = n;
    }
    return out;
  }

  // changes come in pages of 20, newest first; evOffset is the page shown
  const PAGE = 20;
  let evOffset = 0;
  function renderEvents(pg) {
    const ev = pg.events || [];
    const pages = Math.max(1, Math.ceil(pg.total / PAGE));
    $("#net-pager").hidden = pg.total <= PAGE;
    const cur = Math.floor(pg.offset / PAGE) + 1;
    $("#net-page").hidden = pg.total <= PAGE;
    $("#net-page").textContent = `page ${cur} of ${pages} · ${pg.total} changes, newest first`;
    const narrow = matchMedia("(max-width: 480px)").matches;
    $("#net-pages").innerHTML = pageList(cur, pages, narrow).map((n) => n === 0 ? '<span class="desc">…</span>'
      : `<button type="button" data-page="${n}"${n === cur ? ' class="on" aria-current="page"' : ""}>${n}</button>`).join("");
    $("#net-newer").disabled = pg.offset <= 0;
    $("#net-older").disabled = pg.offset + PAGE >= pg.total;
    const rows = ev.map((e) => {
      const [txt, cls] = evText[e.kind] || [e.kind, ""];
      const who = isPrivate() ? `host-${e.ip.split(".").pop()}` : e.device;
      const detail = e.kind === "ip" ? ip(e.detail) : e.kind.startsWith("port") ? e.detail : "";
      return `<tr><td class="desc mono">${esc(when(e.t))}</td>
        <td><span class="badge ${cls}">${esc(txt)}</span></td>
        <td>${esc(who)} <span class="desc">${esc(detail)}</span></td></tr>`;
    }).join("");
    $("#net-events").innerHTML = rows || '<tr><td class="desc">No changes yet. They show up from the second scan on.</td></tr>';
  }

  async function load() {
    const q = "?network=" + encodeURIComponent(selected);
    try { data = await getJSON("api/net/devices" + q); } catch { return; }
    render();
    await loadEvents();
  }

  async function loadEvents() {
    const q = `?network=${encodeURIComponent(selected)}&limit=${PAGE}&offset=${evOffset}`;
    let pg;
    try { pg = await getJSON("api/net/events" + q); } catch { return; } // keep old
    if (evOffset > 0 && evOffset >= pg.total) { // old changes expired: back to the last page
      evOffset = Math.max(0, (Math.ceil(pg.total / PAGE) - 1) * PAGE);
      return loadEvents();
    }
    renderEvents(pg);
  }

  // while scanning: poll progress; when done, jump to the scanned network
  let wasRunning = false;
  async function poll() {
    await load();
    const p = data?.progress;
    if (wasRunning && p && !p.running) {
      await loadNetworks();
      if (p.network && p.network !== selected) { selected = p.network; evOffset = 0; renderNetworks(); await load(); }
    }
    wasRunning = !!p?.running;
  }

  $("#net-scan").onclick = async () => {
    const q = $("#net-ports").checked ? "?ports=1" : "";
    const r = await fetch("api/net/scan" + q, { method: "POST", headers: XH });
    if (!r.ok) {
      $("#net-status").innerHTML = `<span class="warn-text">${esc((await r.text()).trim())}</span>`;
      return;
    }
    wasRunning = true;
    poll();
  };

  // ---- views: Devices | Tools ----
  const VIEWS = ["devices", "tools"];
  let current = sessionStorage.getItem("net-view") || "devices", toolsReady = null;
  function loadTools() {
    toolsReady ??= new Promise((ok, fail) => {
      const sc = document.createElement("script");
      sc.src = "m/net/tools.js";
      sc.onload = () => { window.zrnoNetTools.mount($("#net-v-tools")); ok(); };
      sc.onerror = fail;
      document.body.append(sc);
    });
    return toolsReady;
  }
  async function view(v) {
    if (!VIEWS.includes(v)) v = "devices";
    current = v;
    sessionStorage.setItem("net-view", v);
    window.zrno.setHash("net", v); // the address shows the view: #net/tools can be bookmarked
    sec.querySelectorAll("#net-views button").forEach((b) => b.classList.toggle("on", b.dataset.view === v));
    $("#net-v-devices").hidden = v !== "devices";
    $("#net-v-tools").hidden = v !== "tools";
    if (v === "tools") { await loadTools(); window.zrnoNetTools.load(); }
  }
  $("#net-views").onclick = (e) => { if (e.target.dataset.view) view(e.target.dataset.view); };

  // v: the view from the address (#net/tools), "" = the last one used here
  async function open(v) {
    await view(v || current);
    await loadNetworks();
    await poll();
  }
  window.zrno.tab("net", {
    load: open,
    onPrivacy: () => { renderNetworks(); load(); window.zrnoNetTools?.render(); },
  });
})();

"use strict";
// PocketOps tab: Overview | Network | Services | Logs. Loaded by the core
// UI (app.js) via window.zrno.
(() => {
  const { esc, ip, mac, ssid, scrub, getJSON, bytes, duration, setDL, isShown } = window.zrno;
  const sec = document.getElementById("ops");
  const VIEWS = { overview: "Overview", network: "Network", services: "Services", logs: "Logs" };
  sec.innerHTML = `
    <div class="seg" id="ops-views">${Object.entries(VIEWS).map(([k, t]) =>
      `<button type="button" data-view="${k}">${t}</button>`).join("")}</div>

    <div id="ops-v-overview">
      <div class="grid metrics">
        <article class="card metric" id="m-cpu">
          <div class="label">CPU</div>
          <div class="value"><span class="num">–</span><span class="unit">%</span></div>
          <canvas></canvas>
          <div class="sub"></div>
        </article>
        <article class="card metric" id="m-mem">
          <div class="label">Memory</div>
          <div class="value"><span class="num">–</span><span class="unit">MiB</span></div>
          <canvas></canvas>
          <div class="sub"></div>
        </article>
        <article class="card metric" id="m-temp">
          <div class="label">Temperature</div>
          <div class="value"><span class="num">–</span><span class="unit">°C</span></div>
          <canvas></canvas>
          <div class="sub"></div>
        </article>
        <article class="card metric" id="m-net">
          <div class="label">Network <span class="legend"><i class="rx"></i>down <i class="tx"></i>up</span></div>
          <div class="value"><span class="num">–</span><span class="unit"></span></div>
          <canvas></canvas>
          <div class="sub"></div>
        </article>
      </div>
      <div class="grid two">
        <article class="card"><h2>System</h2><dl id="sysinfo"></dl></article>
        <article class="card"><h2>Health</h2><dl id="health"></dl></article>
      </div>
      <p class="desc" id="ops-updated">updates every 2 s · <span id="updated"></span></p>
    </div>

    <div id="ops-v-network" hidden>
      <div class="grid two">
        <article class="card"><h2>Connection</h2><dl id="netinfo"></dl></article>
        <article class="card"><h2>Wi-Fi fallback</h2><dl id="fallback"></dl></article>
      </div>
      <article class="card"><h2>Saved networks</h2><table id="saved"></table>
        <p class="ops-msg desc" id="wifi-msg"></p>
        <details class="ops-add" id="wifi-add">
          <summary>Add a network</summary>
          <form id="wifi-form" autocomplete="off">
            <label>Network name <input id="wifi-ssid" maxlength="32" spellcheck="false" autocapitalize="off" required></label>
            <label>Password <input id="wifi-pass" type="password" maxlength="64" autocomplete="new-password"
              placeholder="empty for an open network"></label>
            <label>Priority <input id="wifi-prio" type="number" min="0" max="100" value="10"></label>
            <label class="ops-chk"><input type="checkbox" id="wifi-hidden"> hidden network</label>
            <button type="submit">Save network</button>
          </form>
          <p class="desc">Higher priority wins when several saved networks are in range. The Pi switches by
            itself: from its own access point within a minute, otherwise when the current network goes away.</p>
        </details>
      </article>
    </div>

    <div id="ops-v-services" hidden>
      <article class="card"><h2>Services</h2><table id="svc"></table><p class="ops-msg desc" id="svc-msg"></p></article>
    </div>

    <div id="ops-v-logs" hidden>
      <article class="card">
        <div class="toolbar">
          <select id="logunit"><option value="">All (system)</option></select>
          <select id="logprio">
            <option value="">All levels</option>
            <option value="warning">Warnings+</option>
            <option value="err">Errors</option>
          </select>
          <button id="logrefresh" type="button">Refresh</button>
        </div>
        <pre id="logout">…</pre>
      </article>
    </div>`;

  const $ = (s) => sec.querySelector(s);
  const MAX_POINTS = 900; // 30 min at 2 s
  const MIN_WINDOW = 150; // graphs show at least 5 min
  const css = getComputedStyle(document.documentElement);
  const C = (name) => css.getPropertyValue(name).trim();
  const mib = (b) => (b / 1048576).toFixed(0);
  const rate = (b) => bytes(b) + "/s";

  let hist = [], sys = null;
  let current = VIEWS[sessionStorage.getItem("ops-view")] ? sessionStorage.getItem("ops-view") : "overview";
  const visible = (v) => isShown("ops") && current === v && !document.hidden;

  // ---------- sparkline ----------
  function spark(canvas, series, { max, min = 0 } = {}) {
    const dpr = window.devicePixelRatio || 1;
    const w = canvas.clientWidth, h = canvas.clientHeight;
    if (!w) return;
    if (canvas.width !== w * dpr) { canvas.width = w * dpr; canvas.height = h * dpr; }
    const ctx = canvas.getContext("2d");
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    ctx.clearRect(0, 0, w, h);

    let top = max;
    if (top == null) {
      top = 0;
      for (const s of series) for (const v of s.data) top = Math.max(top, v);
      top = top * 1.15 || 1;
    }
    ctx.strokeStyle = C("--line");
    ctx.lineWidth = 1;
    ctx.beginPath(); ctx.moveTo(0, h - 0.5); ctx.lineTo(w, h - 0.5); ctx.stroke();

    for (const s of series) {
      const n = s.data.length;
      if (n < 2) continue;
      // x axis spans the data we have (at least 5 min), newest point on the right edge
      const span = Math.max(n, MIN_WINDOW) - 1;
      const x = (i) => w - ((n - 1 - i) / span) * w;
      const y = (v) => h - 2 - ((Math.min(v, top) - min) / (top - min)) * (h - 4);
      ctx.beginPath();
      s.data.forEach((v, i) => (i ? ctx.lineTo(x(i), y(v)) : ctx.moveTo(x(i), y(v))));
      ctx.strokeStyle = s.color; ctx.lineWidth = 1.5; ctx.lineJoin = "round";
      ctx.stroke();
      if (s.fill) {
        ctx.lineTo(x(n - 1), h); ctx.lineTo(x(0), h); ctx.closePath();
        const g = ctx.createLinearGradient(0, 0, 0, h);
        g.addColorStop(0, s.color + "40"); g.addColorStop(1, s.color + "00");
        ctx.fillStyle = g; ctx.fill();
      }
    }
  }

  // ---------- overview ----------
  function renderMetrics() {
    const s = hist[hist.length - 1];
    if (!s) return;
    const used = s.memTotal - s.memAvail;
    const tempCls = s.tempC >= 75 ? "bad-text" : s.tempC >= 65 ? "warn-text" : "";

    $("#m-cpu .num").textContent = s.cpu.toFixed(0);
    $("#m-cpu .sub").textContent = `load ${s.load1.toFixed(2)} · ${s.load5.toFixed(2)} · ${s.load15.toFixed(2)}`;
    spark($("#m-cpu canvas"), [{ data: hist.map((x) => x.cpu), color: C("--accent"), fill: true }], { max: 100 });

    $("#m-mem .num").textContent = mib(used);
    $("#m-mem .unit").textContent = `/ ${mib(s.memTotal)} MiB`;
    $("#m-mem .sub").textContent = `available ${mib(s.memAvail)} MiB · zram ${bytes(s.zramData)}`;
    spark($("#m-mem canvas"), [{ data: hist.map((x) => (x.memTotal - x.memAvail) / 1048576), color: C("--blue"), fill: true }],
      { max: s.memTotal / 1048576 });

    const tn = $("#m-temp .num");
    tn.textContent = s.tempC.toFixed(1);
    tn.className = "num " + tempCls;
    $("#m-temp .sub").textContent = `uptime ${duration(s.uptime)}`;
    spark($("#m-temp canvas"), [{ data: hist.map((x) => x.tempC), color: C("--amber"), fill: true }], { min: 20, max: 85 });

    const [v, u] = rate(s.rxBps + s.txBps).split(" ");
    $("#m-net .num").textContent = v;
    $("#m-net .unit").textContent = u;
    $("#m-net .sub").textContent = `↓ ${rate(s.rxBps)} · ↑ ${rate(s.txBps)}`;
    spark($("#m-net canvas"), [
      { data: hist.map((x) => x.rxBps), color: C("--accent"), fill: true },
      { data: hist.map((x) => x.txBps), color: C("--blue") },
    ]);

    $("#updated").textContent = new Date(s.t).toLocaleTimeString();
    renderSystem();
  }

  async function loadSystem() {
    try { sys = await getJSON("api/ops/system"); } catch { return; }
    renderSystem();
  }

  function renderSystem() {
    if (!sys) return;
    const s = hist[hist.length - 1] || {};
    setDL($("#sysinfo"), [
      ["Model", sys.model],
      ["OS", sys.os],
      ["Kernel", sys.kernel],
      ["CPU", sys.cpuMHz ? `${sys.cpu} @ ${sys.cpuMHz} MHz` : sys.cpu],
      s.diskTotal && ["Disk /", `${bytes(s.diskUsed)} / ${bytes(s.diskTotal)} (${(100 * s.diskUsed / s.diskTotal).toFixed(0)}%)`],
      s.rxTotal != null && ["Wi-Fi total", `↓ ${bytes(s.rxTotal)} · ↑ ${bytes(s.txTotal)}`],
    ]);
    const h = sys.health || [];
    const now = h.filter((x) => x.endsWith("now"));
    setDL($("#health"), [
      ["Power / throttling", sys.throttled === "" ? "unknown" : h.length ? h.join(", ") : "OK, no issues since boot",
        sys.throttled === "" ? "" : now.length ? "bad-text" : h.length ? "warn-text" : "ok-text"],
      ["Raw flags", sys.throttled],
      s.tempC != null && ["Temperature", `${s.tempC.toFixed(1)} °C`, s.tempC >= 75 ? "bad-text" : s.tempC >= 65 ? "warn-text" : "ok-text"],
      s.memTotal && ["Memory pressure", s.memAvail / s.memTotal < 0.1 ? "high" : "OK", s.memAvail / s.memTotal < 0.1 ? "warn-text" : "ok-text"],
    ]);
  }

  // ---------- network ----------
  async function loadNetwork() {
    let n;
    try { n = await getJSON("api/ops/network"); } catch { return; }
    for (const s of n.saved || []) ssid(s.name); // register aliases in a stable order

    const sig = n.signalDbm;
    const sigTxt = sig == null ? "" : `${sig} dBm (${sig >= -55 ? "excellent" : sig >= -67 ? "good" : sig >= -75 ? "fair" : "weak"})`;
    setDL($("#netinfo"), [
      ["Mode", n.mode === "ap" ? "Access point (PocketOps)" : n.mode === "client" ? "Wi-Fi client" : "Offline",
        n.mode === "client" ? "ok-text" : n.mode === "ap" ? "warn-text" : "bad-text"],
      ["Network", ssid(n.ssid)],
      n.mode === "client" && ["Signal", sigTxt, sig != null && sig < -75 ? "warn-text" : ""],
      ["IP address", ip(n.ip)],
      ["Gateway", ip(n.gateway)],
      ["DNS", ip(n.dns)],
      ["MAC", mac(n.mac)],
      ["Interface", n.iface],
    ]);

    const f = n.fallback;
    if (f) {
      const age = Math.round(Date.now() / 1000 - f.ts);
      setDL($("#fallback"), [
        ["Service state", f.mode],
        f.mode === "ap" && ["Clients on AP", f.clients],
        f.mode === "ap" && ["AP idle", `${f.idle}s (rescan at ${f.apIdle}s)`],
        f.mode !== "ap" && f.lost > 0 && ["No connection for", `${f.lost}s (AP at ${f.lostWait}s)`, "warn-text"],
        ["Last check", `${age}s ago`, age > 60 ? "bad-text" : ""],
      ]);
    } else {
      setDL($("#fallback"), [["Status", "no data (is pocketops-wifi running?)", "warn-text"]]);
    }

    const rows = (n.saved || []).slice().sort((a, b) => b.priority - a.priority).map((s) => `
      <tr><td>${s.name === "pocketops-ap" ? 'PocketOps <span class="desc">(own access point, fallback)</span>' : esc(ssid(s.name))}</td>
        <td class="mono">${esc(s.priority)}</td>
        <td>${s.name === "pocketops-ap" ? "fallback" : s.autoconnect ? "auto" : "manual"}</td>
        <td>${s.active ? '<span class="badge ok">connected</span>'
          : s.name === "pocketops-ap" ? "" : `<button type="button" class="ops-btn" data-forget="${esc(s.name)}">Forget</button>`}</td></tr>`).join("");
    $("#saved").innerHTML = `<tr><th>Name</th><th>Priority</th><th>Connect</th><th></th></tr>${rows}`;
  }

  // ---------- actions ----------
  const XH = { "X-Zrno": "1" };
  async function act(url, opts, msgEl) {
    msgEl.className = "ops-msg desc";
    msgEl.textContent = "…";
    let r;
    try { r = await fetch(url, { ...opts, headers: { ...XH, ...(opts.headers || {}) } }); }
    catch { msgEl.textContent = "can't reach the Pi"; msgEl.className = "ops-msg bad-text"; return false; }
    if (r.ok) { msgEl.textContent = ""; return true; }
    msgEl.textContent = (await r.text()).trim() || `failed (${r.status})`;
    msgEl.className = "ops-msg bad-text";
    return false;
  }

  $("#saved").onclick = async (e) => {
    const name = e.target.dataset.forget;
    if (!name || !confirm(`Forget the Wi-Fi network "${ssid(name)}"? The Pi won't connect to it any more.`)) return;
    if (await act("api/ops/wifi/" + encodeURIComponent(name), { method: "DELETE" }, $("#wifi-msg"))) loadNetwork();
  };
  $("#wifi-form").onsubmit = async (e) => {
    e.preventDefault();
    const body = {
      ssid: $("#wifi-ssid").value.trim(), password: $("#wifi-pass").value,
      priority: +$("#wifi-prio").value || 0, hidden: $("#wifi-hidden").checked,
    };
    const ok = await act("api/ops/wifi", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) }, $("#wifi-msg"));
    if (!ok) return;
    $("#wifi-form").reset();
    $("#wifi-add").open = false;
    $("#wifi-msg").className = "ops-msg ok-text";
    $("#wifi-msg").textContent = `saved "${ssid(body.ssid)}"`;
    loadNetwork();
  };

  const restartWarn = {
    "pocketops-dashboard.service": "The dashboard restarts; this page reconnects in a few seconds.",
    "NetworkManager.service": "Wi-Fi drops for a few seconds, and this page with it. If no network comes back, the Pi starts its own access point.",
    "pocketops-wifi.service": "The Wi-Fi fallback checks the networks again; the connection may switch.",
  };

  // ---------- services ----------
  async function loadServices() {
    let list;
    try { list = await getJSON("api/ops/services"); } catch { return; }
    const rows = (list || []).map((s) => {
      const cls = s.active === "active" ? "ok" : s.active === "failed" ? "bad" : s.active === "activating" ? "warn" : "";
      const name = s.unit.replace(/\.service$/, "");
      return `<tr><td>${esc(name)}<div class="desc">${esc(s.description)}</div></td>
        <td><span class="badge ${cls}">${esc(s.active)} (${esc(s.sub)})</span></td>
        <td class="mono">${s.memoryBytes ? bytes(s.memoryBytes) : "—"}</td>
        <td class="desc mono hide-sm">${esc(s.since || "")}</td>
        <td><button type="button" class="ops-btn" data-restart="${esc(s.unit)}">Restart</button></td></tr>`;
    }).join("");
    $("#svc").innerHTML = `<tr><th>Service</th><th>Status</th><th>Memory</th><th class="hide-sm">Since</th><th></th></tr>${rows}`;
  }
  $("#svc").onclick = async (e) => {
    const unit = e.target.dataset.restart;
    if (!unit) return;
    const name = unit.replace(/\.service$/, "");
    if (!confirm(`Restart ${name}?${restartWarn[unit] ? "\n\n" + restartWarn[unit] : ""}`)) return;
    e.target.disabled = true;
    if (await act(`api/ops/services/${encodeURIComponent(unit)}/restart`, { method: "POST" }, $("#svc-msg"))) {
      $("#svc-msg").className = "ops-msg ok-text";
      $("#svc-msg").textContent = `${name} restarted`;
    }
    setTimeout(loadServices, 1500);
  };

  // ---------- logs ----------
  let unitsLoaded = false;
  async function loadLogs() {
    const q = new URLSearchParams({ unit: $("#logunit").value, prio: $("#logprio").value, n: 300 });
    let r;
    try { r = await getJSON("api/ops/logs?" + q); } catch (e) { $("#logout").textContent = String(e); return; }
    if (!unitsLoaded) {
      for (const u of r.units) $("#logunit").add(new Option(u.replace(/\.service$/, ""), u));
      unitsLoaded = true;
    }
    const pre = $("#logout");
    pre.textContent = scrub(r.lines.join("\n")) || "(no entries)";
    pre.scrollTop = pre.scrollHeight;
  }
  $("#logrefresh").onclick = loadLogs;
  $("#logunit").onchange = loadLogs;
  $("#logprio").onchange = loadLogs;

  // ---------- views ----------
  const loaders = { overview: renderMetrics, network: loadNetwork, services: loadServices, logs: loadLogs };
  function view(v) {
    if (!VIEWS[v]) v = "overview";
    current = v;
    sessionStorage.setItem("ops-view", v);
    sec.querySelectorAll("#ops-views button").forEach((b) => b.classList.toggle("on", b.dataset.view === v));
    for (const k in VIEWS) $(`#ops-v-${k}`).hidden = k !== v;
    window.zrno.setHash("ops", v);
    loaders[v]();
  }
  $("#ops-views").onclick = (e) => { if (e.target.dataset.view) view(e.target.dataset.view); };

  // ---------- live data ----------
  async function start() {
    try { hist = (await getJSON("api/ops/history")) || []; } catch { hist = []; }
    if (visible("overview")) renderMetrics();
    const es = new EventSource("api/ops/stream");
    es.onmessage = (e) => {
      hist.push(JSON.parse(e.data));
      if (hist.length > MAX_POINTS) hist.splice(0, hist.length - MAX_POINTS);
      window.zrno.alive();
      if (visible("overview")) renderMetrics();
    };
  }
  setInterval(() => {
    if (visible("network")) loadNetwork();
    if (visible("services")) loadServices();
  }, 10000);
  setInterval(() => { if (!document.hidden) loadSystem(); }, 30000);
  window.addEventListener("resize", () => { if (visible("overview")) renderMetrics(); });
  loadSystem();
  start();

  window.zrno.tab("ops", {
    load: (v) => view(v || current),
    onPrivacy: () => { if (current === "network") loadNetwork(); if (current === "logs") loadLogs(); },
  });
})();

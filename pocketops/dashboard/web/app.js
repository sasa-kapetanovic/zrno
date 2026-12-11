"use strict";

const $ = (s) => document.querySelector(s);
const MAX_POINTS = 900; // 30 min at 2 s
const MIN_WINDOW = 150; // graphs show at least 5 min
const css = getComputedStyle(document.documentElement);
const C = (name) => css.getPropertyValue(name).trim();

let hist = [];

// ---------- privacy mode (for screenshots) ----------
let privacy = localStorage.getItem("pocketops-privacy") === "1";
const aliases = new Map();
function ssid(name) {
  if (!privacy || !name || /^pocketops/i.test(name)) return name;
  if (!aliases.has(name)) aliases.set(name, "Wi-Fi " + String.fromCharCode(65 + aliases.size));
  return aliases.get(name);
}
const ip = (v) => (privacy && v ? v.replace(/\b\d{1,3}\.\d{1,3}\.\d{1,3}\.(\d{1,3})/g, "x.x.x.$1") : v);
const mac = (v) => (privacy && v ? v.replace(/\b([0-9A-Fa-f]{2}[:-]){3}([0-9A-Fa-f]{2}[:-]){2}[0-9A-Fa-f]{2}\b/g,
  (m) => m.slice(0, 8) + ":xx:xx:xx") : v);
function scrub(text) {
  if (!privacy) return text;
  let t = mac(ip(text));
  for (const [real, alias] of aliases) t = t.split(real).join(alias);
  return t;
}
let lastMsg = 0;

// ---------- formatting ----------
const mib = (b) => (b / 1048576).toFixed(0);
function bytes(b) {
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return `${b.toFixed(b < 10 && i ? 1 : 0)} ${u[i]}`;
}
const rate = (b) => bytes(b) + "/s";
function duration(s) {
  s = Math.floor(s);
  const d = Math.floor(s / 86400), h = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
  return d ? `${d}d ${h}h ${m}m` : h ? `${h}h ${m}m` : `${m}m ${s % 60}s`;
}
const esc = (v) => String(v ?? "").replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);

function setDL(el, rows) {
  el.innerHTML = rows.filter(Boolean)
    .map(([k, v, cls]) => `<dt>${esc(k)}</dt><dd class="${cls || ""}">${esc(v === "" || v == null ? "—" : v)}</dd>`)
    .join("");
}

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

async function getJSON(url) {
  const r = await fetch(url, { cache: "no-store" });
  if (!r.ok) throw new Error(`${url}: ${r.status}`);
  return r.json();
}

let sys = null;
async function loadSystem() {
  try { sys = await getJSON("api/system"); } catch { return; }
  $("#host").textContent = sys.hostname;
  document.title = `PocketOps · ${sys.hostname}`;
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
  try { n = await getJSON("api/network"); } catch { return; }
  const m = $("#mode");
  for (const s of n.saved || []) ssid(s.name); // register aliases in a stable order
  m.textContent = n.mode === "ap" ? "AP mode" : n.mode === "client" ? ssid(n.ssid) || "online" : "offline";
  m.className = "mode " + n.mode;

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
      <td>${s.active ? '<span class="badge ok">connected</span>' : ""}</td></tr>`).join("");
  $("#saved").innerHTML = `<tr><th>Name</th><th>Priority</th><th>Connect</th><th></th></tr>${rows}`;
}

// ---------- services ----------
async function loadServices() {
  let list;
  try { list = await getJSON("api/services"); } catch { return; }
  const rows = list.map((s) => {
    const cls = s.active === "active" ? "ok" : s.active === "failed" ? "bad" : s.active === "activating" ? "warn" : "";
    const name = s.unit.replace(/\.service$/, "");
    return `<tr><td>${esc(name)}<div class="desc">${esc(s.description)}</div></td>
      <td><span class="badge ${cls}">${esc(s.active)} (${esc(s.sub)})</span></td>
      <td class="mono">${s.memoryBytes ? bytes(s.memoryBytes) : "—"}</td>
      <td class="desc mono hide-sm">${esc(s.since || "")}</td></tr>`;
  }).join("");
  $("#svc").innerHTML = `<tr><th>Service</th><th>Status</th><th>Memory</th><th class="hide-sm">Since</th></tr>${rows}`;
}

// ---------- logs ----------
let unitsLoaded = false;
async function loadLogs() {
  if (privacy && !aliases.size) await loadNetwork(); // need Wi-Fi aliases to scrub logs
  const unit = $("#logunit").value, prio = $("#logprio").value;
  const q = new URLSearchParams({ unit, prio, n: 300 });
  let r;
  try { r = await getJSON("api/logs?" + q); } catch (e) { $("#logout").textContent = String(e); return; }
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

// ---------- tabs ----------
let current = "overview";
const loaders = { network: loadNetwork, services: loadServices, logs: loadLogs };
const privacyHooks = [];
function show(tab) {
  if (!(tab in loaders) && tab !== "overview") tab = "overview";
  current = tab;
  document.querySelectorAll("nav button").forEach((b) => b.classList.toggle("on", b.dataset.tab === tab));
  document.querySelectorAll(".tab").forEach((s) => s.classList.toggle("on", s.id === tab));
  if (loaders[tab]) loaders[tab]();
  if (tab === "overview") renderMetrics();
  history.replaceState(null, "", "#" + tab);
}
document.querySelectorAll("nav button").forEach((b) => (b.onclick = () => show(b.dataset.tab)));

// ---------- modules (Pocket*) ----------
// Each enabled module gets a nav button and an empty <section>; its tab.js
// fills the section and calls zrno.tab(id, { load, onPrivacy }).
window.zrno = {
  esc, ip, mac, getJSON, ssid,
  isPrivate: () => privacy,
  tab(id, { load, onPrivacy } = {}) {
    if (load) {
      loaders[id] = load;
      if (current === id) load();
    }
    if (onPrivacy) privacyHooks.push(onPrivacy);
  },
};
async function loadModules() {
  let mods = [];
  try { mods = await getJSON("api/modules"); } catch { return; }
  const nav = $("#tabs"), main = $("main");
  const waits = mods.map((m) => {
    const b = document.createElement("button");
    b.dataset.tab = m.id;
    b.textContent = m.title;
    b.onclick = () => show(m.id);
    nav.insertBefore(b, nav.querySelector('[data-tab="services"]'));
    const sec = document.createElement("section");
    sec.id = m.id;
    sec.className = "tab";
    main.append(sec);
    if (m.css) {
      const l = document.createElement("link");
      l.rel = "stylesheet";
      l.href = `m/${m.id}/tab.css`;
      document.head.append(l);
    }
    return new Promise((ok) => {
      const sc = document.createElement("script");
      sc.src = `m/${m.id}/tab.js`;
      sc.onload = sc.onerror = ok;
      document.body.append(sc);
    });
  });
  await Promise.all(waits);
}

// ---------- live data ----------
async function start() {
  try { hist = await getJSON("api/history"); } catch { hist = []; }
  renderMetrics();
  const es = new EventSource("api/stream");
  es.onmessage = (e) => {
    hist.push(JSON.parse(e.data));
    if (hist.length > MAX_POINTS) hist.splice(0, hist.length - MAX_POINTS);
    lastMsg = Date.now();
    if (current === "overview" && !document.hidden) renderMetrics();
  };
}

function setPrivacy(on) {
  privacy = on;
  localStorage.setItem("pocketops-privacy", on ? "1" : "0");
  const b = $("#privacy");
  b.classList.toggle("on", on);
  b.textContent = on ? "Privacy on" : "Privacy";
  b.title = on ? "Wi-Fi names, IPs and MACs are masked" : "Mask Wi-Fi names, IPs and MACs (for screenshots)";
  loadNetwork();
  if (current === "logs") loadLogs();
  privacyHooks.forEach((f) => f());
}
$("#privacy").onclick = () => setPrivacy(!privacy);
setPrivacy(privacy);

setInterval(() => $("#live").classList.toggle("on", Date.now() - lastMsg < 6000), 1000);
setInterval(() => { if (!document.hidden) { loadNetwork(); if (current === "services") loadServices(); } }, 10000);
setInterval(() => { if (!document.hidden) { loadSystem(); } }, 30000);
window.addEventListener("resize", renderMetrics);

loadSystem();
loadNetwork();
start();
loadModules().then(() => show(location.hash.slice(1) || "overview"));

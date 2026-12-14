"use strict";
// zrno core UI: header (box name, Wi-Fi mode, privacy), module tabs and the
// helpers modules use through window.zrno. Everything else lives in the
// modules' own tab.js (served at m/<id>/).

const $ = (s) => document.querySelector(s);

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

// ---------- formatting ----------
function bytes(b) {
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return `${b.toFixed(b < 10 && i ? 1 : 0)} ${u[i]}`;
}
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

// toLogin: the session ended (logged out elsewhere, expired): back to the
// login page, keeping the current view in the #fragment.
function toLogin() { location.replace("login" + location.hash); }

async function getJSON(url) {
  const r = await fetch(url, { cache: "no-store" });
  if (r.status === 401) toLogin();
  if (!r.ok) throw new Error(`${url}: ${r.status}`);
  return r.json();
}

// ---------- account menu ----------
const XH = { "X-Zrno": "1" };
async function loadAccount() {
  let s;
  try { s = await getJSON("api/session"); } catch { // -no-auth: the menu only has Modules
    $("#account").hidden = false;
    $("#acc-user").textContent = "Menu";
    for (const id of ["#acc-info", "#acc-others", "#acc-out"]) $(id).hidden = true;
    return;
  }
  const others = s.sessions.filter((x) => x.id !== s.current.id).length;
  $("#account").hidden = false;
  $("#acc-user").textContent = privacy ? "Account" : s.current.user; // screenshots: no username
  $("#acc-info").textContent = s.current.basic ? "logged in with a password header (script)"
    : others ? `also logged in on ${others} other device${others > 1 ? "s" : ""}` : "not logged in anywhere else";
  $("#acc-others").disabled = !others;
}
$("#acc-out").onclick = async () => {
  await fetch("api/logout", { method: "POST", headers: XH });
  toLogin();
};
$("#acc-others").onclick = async () => {
  if (!confirm("Log out every other phone and computer?")) return;
  await fetch("api/logout?others=1", { method: "POST", headers: XH });
  $("#account").open = false;
  loadAccount();
};

// ---------- modules: switch them on / off (core, so it works with any module off) ----------
let modStates = [];
function modsOff() {
  return [...document.querySelectorAll("#mods-list input")].filter((c) => !c.checked).map((c) => c.dataset.id);
}
// Apply is possible when a switch moved, or when a choice was saved but
// not applied yet (the restart failed)
function modsApplicable() {
  const was = modStates.filter((m) => !m.on).map((m) => m.id).sort().join();
  const pending = modStates.some((m) => m.allowed && !m.error && m.running !== m.on);
  return modsOff().sort().join() !== was || pending;
}
async function openModules() {
  $("#account").open = false;
  try { modStates = await getJSON("api/core/modules"); } catch { return; }
  $("#mods-list").innerHTML = modStates.map((m) => {
    const status = !m.allowed ? '<span class="desc">off in the config file (POCKETOPS_MODULES)</span>'
      : m.error ? `<span class="bad-text">didn't start: ${esc(m.error)}</span>`
      : m.running ? (m.on ? '<span class="ok-text">running</span>' : '<span class="warn-text">running, off after restart</span>')
      : m.on ? '<span class="warn-text">on after restart</span>' : '<span class="desc">off</span>';
    return `<label class="mods-row${m.allowed ? "" : " locked"}">
      <span><b>${esc(m.title)}</b><span class="desc mods-about">${esc(m.about)}</span>${status}</span>
      <input type="checkbox" class="switch" data-id="${esc(m.id)}"${m.on ? " checked" : ""}${m.allowed && m.settable ? "" : " disabled"}>
    </label>`;
  }).join("");
  const settable = modStates.some((m) => m.settable);
  $("#mods-msg").className = "mods-msg desc";
  $("#mods-msg").textContent = settable ? "" : "No database on this box: switch modules with POCKETOPS_MODULES instead.";
  $("#mods-save").disabled = !modsApplicable();
  $("#mods-save").textContent = "Apply and restart";
  $("#mods").showModal();
}
$("#acc-mods").onclick = openModules;
$("#mods-cancel").onclick = () => $("#mods").close();
$("#mods-list").onchange = () => { $("#mods-save").disabled = !modsApplicable(); };
$("#mods-save").onclick = async () => {
  const off = modsOff();
  const was = modStates.filter((m) => m.running).map((m) => m.title);
  const now = modStates.filter((m) => m.allowed && !off.includes(m.id)).map((m) => m.title);
  const goingOff = was.filter((t) => !now.includes(t));
  if (goingOff.length && !confirm(`Turn off ${goingOff.join(", ")}? Its tab goes away until you turn it on again; its data is kept.`)) return;
  $("#mods-save").disabled = true;
  $("#mods-save").textContent = "Restarting…";
  const r = await fetch("api/core/modules", { method: "PUT", headers: { ...XH, "Content-Type": "application/json" }, body: JSON.stringify({ off }) })
    .catch(() => null);
  if (!r || !r.ok) {
    $("#mods-msg").className = "mods-msg bad-text";
    $("#mods-msg").textContent = r ? (await r.text()).trim() : "can't reach the Pi";
    $("#mods-save").disabled = false;
    $("#mods-save").textContent = "Apply and restart";
    return;
  }
  const res = await r.json();
  if (!res.restarting) { $("#mods-msg").textContent = res.note; return; }
  $("#mods-msg").textContent = "The dashboard is restarting…";
  // wait until the new set of modules runs, then load the page again
  const want = modStates.filter((m) => m.allowed && !off.includes(m.id)).map((m) => m.id).join();
  const until = Date.now() + 30000;
  await new Promise((ok) => setTimeout(ok, 1500));
  while (Date.now() < until) {
    try {
      const mods = await getJSON("api/modules");
      if (mods.map((m) => m.id).join() === want) break;
    } catch { /* restarting */ }
    await new Promise((ok) => setTimeout(ok, 1000));
  }
  location.reload();
};

document.addEventListener("click", (e) => { // close the menu when clicking elsewhere
  if (!e.target.closest("#account")) $("#account").open = false;
});

// ---------- header: which box, how it is connected ----------
let lastAlive = 0;
async function loadBox() {
  let b;
  try { b = await getJSON("api/box"); } catch { return; }
  lastAlive = Date.now();
  for (const s of b.saved) ssid(s); // register aliases in a stable order
  $("#host").textContent = b.hostname;
  document.title = `zrno · ${b.hostname}`;
  const m = $("#mode");
  m.textContent = b.mode === "ap" ? "AP mode" : b.mode === "client" ? ssid(b.ssid) || "online" : "offline";
  m.className = "mode " + b.mode;
}

// ---------- tabs: one per module ----------
// The hash is "#<module>" or "#<module>/<view>"; old PocketOps bookmarks
// (#overview, #logs, …) still land in the right place.
const legacy = { overview: "ops", network: "ops", services: "ops", logs: "ops", devices: "net" };
const loaders = {};
const privacyHooks = [];
let current = "";
let first = "";

function show(id, viewName) {
  if (!loaders[id]) [id, viewName] = [first, ""];
  if (!id) return;
  current = id;
  document.querySelectorAll("#tabs button").forEach((b) => b.classList.toggle("on", b.dataset.tab === id));
  document.querySelectorAll("main > .tab").forEach((s) => s.classList.toggle("on", s.id === id));
  setHash(id, viewName);
  loaders[id](viewName || "");
}
function setHash(id, viewName) {
  if (id === current) history.replaceState(null, "", "#" + id + (viewName ? "/" + viewName : ""));
}
function route() {
  let [id, viewName] = location.hash.slice(1).split("/");
  if (legacy[id]) [id, viewName] = [legacy[id], id === "devices" ? "" : id];
  show(id, viewName);
}

window.zrno = {
  esc, ip, mac, ssid, scrub, getJSON, bytes, duration, setDL, setHash,
  isPrivate: () => privacy,
  isShown: (id) => current === id,
  alive: () => { lastAlive = Date.now(); }, // a module's live stream got data
  // a module's tab.js fills its <section id="<id>"> and registers here
  tab(id, { load, onPrivacy } = {}) {
    loaders[id] = load || (() => {});
    if (onPrivacy) privacyHooks.push(onPrivacy);
  },
};

async function loadModules() {
  let mods = [];
  try { mods = await getJSON("api/modules"); } catch { return; }
  $("#empty").hidden = mods.length > 0;
  const nav = $("#tabs"), main = $("main");
  const waits = mods.map((m) => {
    const b = document.createElement("button");
    b.dataset.tab = m.id;
    b.textContent = m.title;
    b.onclick = () => show(m.id);
    nav.append(b);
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
  first = mods.map((m) => m.id).find((id) => loaders[id]) || "";
}

function setPrivacy(on) {
  privacy = on;
  localStorage.setItem("pocketops-privacy", on ? "1" : "0");
  const b = $("#privacy");
  b.classList.toggle("on", on);
  b.textContent = on ? "Privacy on" : "Privacy";
  b.title = on ? "Wi-Fi names, IPs and MACs are masked" : "Mask Wi-Fi names, IPs and MACs (for screenshots)";
  loadBox();
  if (!$("#account").hidden) loadAccount();
  privacyHooks.forEach((f) => f());
}
$("#privacy").onclick = () => setPrivacy(!privacy);

setInterval(() => $("#live").classList.toggle("on", Date.now() - lastAlive < 25000), 1000);
setInterval(() => { if (!document.hidden) loadBox(); }, 10000);
window.addEventListener("hashchange", route);

(async () => {
  setPrivacy(privacy);
  await loadBox(); // Wi-Fi aliases first, so modules mask names the same way
  loadAccount();
  await loadModules();
  route();
})();

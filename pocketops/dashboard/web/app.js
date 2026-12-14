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
  try { s = await getJSON("api/session"); } catch { return; } // -no-auth: no menu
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

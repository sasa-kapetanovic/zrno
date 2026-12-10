"use strict";
// PocketNet "Devices" tab. Loaded by the core UI (app.js) via window.zrno.
(() => {
  const { esc, ip, mac, getJSON, isPrivate } = window.zrno;
  const sec = document.getElementById("net");
  sec.innerHTML = `
    <article class="card">
      <div class="toolbar">
        <button id="net-scan" type="button">Scan network</button>
        <label class="net-chk"><input type="checkbox" id="net-ports" checked> check common ports</label>
        <span class="net-status desc" id="net-status"></span>
      </div>
      <div class="net-bar" id="net-barbox"><i id="net-bar"></i></div>
      <table id="net-table"></table>
      <p class="desc net-note">Scans only the network the Pi is on (at most 254 addresses), only when you press the button.
        "Online" means it answered within the last ~30 s. Port check tries <span id="net-portlist"></span>.</p>
    </article>`;

  const $ = (s) => sec.querySelector(s);
  let state = null, timer = null;
  const http = { 80: "http", 8080: "http", 8123: "http", 5000: "http", 443: "https", 8443: "https" };
  const phaseText = {
    sweep: "looking for devices", wait: "waiting for answers", names: "resolving names", ports: "checking ports",
  };

  function ago(t) {
    const s = Math.max(0, Math.round(Date.now() / 1000 - t));
    return s < 60 ? `${s}s ago` : s < 3600 ? `${Math.round(s / 60)}m ago` : `${Math.round(s / 3600)}h ago`;
  }
  // privacy mode: host names often contain people's names ("Ana's iPhone")
  const hostname = (d) => (isPrivate() && d.name && !d.self ? `host-${d.ip.split(".").pop()}` : d.name);

  function render() {
    const s = state;
    if (!s) return;
    const btn = $("#net-scan");
    btn.disabled = s.running;
    btn.textContent = s.running ? "Scanning…" : "Scan network";
    $("#net-portlist").textContent = (s.portList || []).map((p) => p.port).join(", ");

    const pct = s.running && s.total ? Math.min(100, (100 * s.done) / s.total) : s.running ? 100 : 0;
    $("#net-barbox").classList.toggle("on", s.running);
    $("#net-bar").style.width = pct + "%";

    const online = (s.devices || []).filter((d) => d.online).length;
    $("#net-status").innerHTML = s.running
      ? `${esc(phaseText[s.phase] || s.phase)}${s.total ? ` · ${s.done}/${s.total}` : ""}`
      : s.error
        ? `<span class="bad-text">${esc(s.error)}</span>`
        : s.finished
          ? `${online} online · ${esc(ip(s.subnet))} · ${ago(s.finished)} (${s.finished - s.started}s)`
          : "not scanned yet";

    const rows = (s.devices || []).map((d) => {
      const tags = [
        d.self && '<span class="net-tag self">this Pi</span>',
        d.gateway && '<span class="net-tag gw">router</span>',
        d.randomMac && '<span class="net-tag">private MAC</span>',
      ].filter(Boolean).join(" ");
      const title = hostname(d) || d.vendor || (d.randomMac ? "phone / laptop?" : "unknown");
      const ports = d.ports == null ? '<span class="desc">—</span>'
        : d.ports.length === 0 ? '<span class="desc">none open</span>'
          : d.ports.map((p) => {
            const label = `<b>${p.port}</b> ${esc(p.service)}`;
            return http[p.port] && !isPrivate()
              ? `<a class="net-port" href="${http[p.port]}://${esc(d.ip)}:${p.port}/" target="_blank" rel="noopener">${label}</a>`
              : `<span class="net-port">${label}</span>`;
          }).join("");
      return `<tr class="${d.online ? "" : "net-off"}">
        <td><span class="badge ${d.online ? "ok" : ""}"></span>${esc(title)} ${tags}
          <div class="desc">${esc(hostname(d) ? d.vendor : "")}</div></td>
        <td class="mono">${esc(ip(d.ip))}</td>
        <td class="mono hide-sm">${esc(mac(d.mac))}</td>
        <td><div class="net-ports">${d.self ? '<span class="desc">—</span>' : ports}</div></td>
        <td class="desc hide-sm">${d.online ? "online" : "seen " + ago(d.lastSeen)}</td></tr>`;
    }).join("");
    $("#net-table").innerHTML = rows
      ? `<tr><th>Device</th><th>IP</th><th class="hide-sm">MAC</th><th>Open ports</th><th class="hide-sm">Seen</th></tr>${rows}`
      : "";

    clearTimeout(timer);
    if (s.running) timer = setTimeout(load, 1000);
  }

  async function load() {
    try { state = await getJSON("api/net/devices"); } catch { return; }
    render();
  }

  $("#net-scan").onclick = async () => {
    const q = $("#net-ports").checked ? "?ports=1" : "";
    const r = await fetch("api/net/scan" + q, { method: "POST", headers: { "X-Zrno": "1" } });
    if (!r.ok) {
      $("#net-status").innerHTML = `<span class="warn-text">${esc((await r.text()).trim())}</span>`;
      return;
    }
    state = await r.json();
    render();
  };

  window.zrno.tab("net", { load, onPrivacy: render });
})();

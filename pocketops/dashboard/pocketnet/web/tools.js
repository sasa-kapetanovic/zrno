"use strict";
// PocketNet "Tools" view: ping, traceroute, DNS lookup, HTTP check, speed test.
// Loaded by tab.js, which calls window.zrnoNetTools.mount(el).
(() => {
  const { esc, ip, getJSON, isPrivate } = window.zrno;
  const XH = { "X-Zrno": "1", "Content-Type": "application/json" };
  const TOOLS = {
    ping: { name: "Ping", hint: "host or IP", note: "Echo requests, one per second. TTL of the answer hints at the system: ~64 Linux / Mac / phones, ~128 Windows, ~255 network gear." },
    trace: { name: "Traceroute", hint: "host or IP", note: "Every router on the way to the target, 3 probes per hop. * = that router doesn't answer (common, not an error)." },
    dns: { name: "DNS", hint: "name, or IP for reverse lookup", note: "Asks the Pi's resolver, or any DNS server you give (e.g. 1.1.1.1 or dns.google), to compare answers and speed." },
    http: { name: "HTTP", hint: "URL or host (https:// by default)", note: "One GET from the Pi: redirects, status, timing per phase and the TLS certificate. On a Pi Zero the TLS step includes ~0.4 s of the Pi's own CPU: compare sites with each other, not with a laptop." },
    speed: { name: "Speed", hint: "", note: "Latency, download and upload through Cloudflare's speed test (speed.cloudflare.com), from the Pi. Uses roughly 10–60 MB of data, so mind phone hotspots. A Pi Zero W tops out around 20–35 Mbit/s (old 2.4 GHz Wi-Fi, slow CPU): on a faster line you see the Pi's limit, while the latency is accurate either way." },
  };
  let el, tool = "ping", job = null, timer = null;
  const $ = (s) => el.querySelector(s);
  // privacy mode: mask IPv4 addresses in anything we print
  const show = (v) => esc(ip(String(v ?? "")));

  function mount(root) {
    el = root;
    el.innerHTML = `
      <article class="card">
        <div class="seg" id="tl-tools">${Object.entries(TOOLS).map(([k, t]) =>
          `<button type="button" data-tool="${k}">${t.name}</button>`).join("")}</div>
        <form class="toolbar" id="tl-form" autocomplete="off">
          <input id="tl-target" spellcheck="false" autocapitalize="off" maxlength="2048">
          <select id="tl-count" title="how many pings"><option>5</option><option>10</option><option>20</option></select>
          <select id="tl-type" title="record type">${["ALL", "A", "AAAA", "CNAME", "MX", "NS", "TXT"].map((x) =>
            `<option>${x}</option>`).join("")}</select>
          <input id="tl-server" placeholder="DNS server (empty = system)" title="IP or name, e.g. 1.1.1.1 or dns.google" spellcheck="false" autocapitalize="off" autocomplete="off" maxlength="253">
          <button type="submit" id="tl-run">Run</button>
          <button type="button" id="tl-stop" hidden>Stop</button>
        </form>
        <div class="net-status desc" id="tl-status"></div>
        <div id="tl-out"></div>
        <p class="desc net-note" id="tl-note"></p>
      </article>`;
    $("#tl-tools").onclick = (e) => { if (e.target.dataset.tool) select(e.target.dataset.tool); };
    $("#tl-form").onsubmit = (e) => { e.preventDefault(); run(); };
    $("#tl-stop").onclick = async () => { await fetch("api/net/tool/stop", { method: "POST", headers: XH }); poll(); };
    select(tool);
  }

  function select(t) {
    tool = t;
    el.querySelectorAll("#tl-tools button").forEach((b) => b.classList.toggle("on", b.dataset.tool === t));
    $("#tl-target").placeholder = TOOLS[t].hint;
    $("#tl-target").hidden = t === "speed"; // fixed server: nothing to type
    $("#tl-count").hidden = t !== "ping";
    $("#tl-type").hidden = $("#tl-server").hidden = t !== "dns";
    $("#tl-note").textContent = TOOLS[t].note;
    render();
  }

  // open(target, tool): used by the device list ("ping this device")
  function open(target, t = "ping") {
    first = false;
    select(t);
    $("#tl-target").value = target;
    $("#tl-target").focus();
  }

  async function run() {
    const target = $("#tl-target").value.trim();
    if (!target && tool !== "speed") { $("#tl-target").focus(); return; }
    const body = { tool, target, count: +$("#tl-count").value, type: $("#tl-type").value, server: tool === "dns" ? $("#tl-server").value.trim() : "" };
    const r = await fetch("api/net/tool", { method: "POST", headers: XH, body: JSON.stringify(body) });
    if (!r.ok) { $("#tl-status").innerHTML = `<span class="warn-text">${esc((await r.text()).trim())}</span>`; return; }
    job = await r.json();
    render();
  }

  let first = true;
  async function poll() {
    try { job = await getJSON("api/net/tool"); } catch { return; }
    if (first && job.tool) { // opening Tools shows the last run, with its tool and target
      first = false;
      if (job.tool !== "speed") $("#tl-target").value = job.target;
      select(job.tool);
      return;
    }
    first = false;
    render();
  }

  // ---- rendering ----
  const t = (v) => (v < 0 ? '<span class="desc">*</span>' : `${v < 10 ? v.toFixed(1) : Math.round(v)} ms`);

  function render() {
    if (!el) return;
    clearTimeout(timer);
    const j = job && job.tool === tool ? job : null; // show the last run of this tool
    const running = !!job?.running;
    $("#tl-run").disabled = running;
    $("#tl-stop").hidden = !running;
    $("#tl-run").textContent = running ? (job.tool === tool ? "Running…" : `${TOOLS[job.tool].name} running…`) : "Run";
    if (running) timer = setTimeout(poll, 500);
    if (!j) { $("#tl-status").textContent = ""; $("#tl-out").innerHTML = ""; return; }

    const target = j.tool === "http" ? (j.http?.url || j.target)
      : j.tool === "speed" && j.speed?.colo ? `${j.target} (${j.speed.colo})` : j.target;
    const addr = j.addr && j.addr !== j.target ? ` (${j.addr})` : "";
    $("#tl-status").innerHTML = `${show(target)}${show(addr)} · `
      + (j.running ? (j.tool === "speed" && j.speed ? `measuring ${j.speed.phase}…` : "running…") : j.error ? `<span class="bad-text">${esc(j.error)}</span>` : "done");
    $("#tl-out").innerHTML = { ping: renderPing, trace: renderTrace, dns: renderDNS, http: renderHTTP, speed: renderSpeed }[j.tool](j) || "";
  }

  function renderPing(j) {
    const p = j.ping;
    if (!p) return "";
    const rows = p.replies.map((r) => `<tr><td class="mono">${r.seq}</td><td class="mono">${show(r.from || "")}</td>
      <td class="mono">${r.ms < 0 ? `<span class="${r.note ? "warn-text" : "desc"}">${esc(r.note || "no answer")}</span>` : t(r.ms)}</td>
      <td class="mono desc">${r.ttl ? "ttl " + r.ttl : ""}</td></tr>`).join("");
    const loss = p.sent ? Math.round((100 * (p.sent - p.received)) / p.sent) : 0;
    const sum = p.sent ? `<p class="mono tl-sum">${p.sent} sent · ${p.received} received ·
      <span class="${loss ? (loss === 100 ? "bad-text" : "warn-text") : "ok-text"}">${loss}% loss</span>
      ${p.received ? ` · min/avg/max ${p.min} / ${p.avg} / ${p.max} ms` : ""}</p>` : "";
    return `<table class="tl-table">${rows}</table>${sum}`;
  }

  function renderTrace(j) {
    const tr = j.trace;
    if (!tr) return "";
    const rows = tr.hops.map((h) => `<tr><td class="mono">${h.ttl}</td>
      <td>${h.addr ? `<span class="mono">${show(h.addr)}</span>${h.name && !isPrivate() ? ` <span class="desc">${esc(h.name)}</span>` : ""}`
        : h.ms.length ? '<span class="desc">no answer</span>' : '<span class="desc">…</span>'}
        ${h.note ? ` <span class="warn-text">${esc(h.note)}</span>` : ""}</td>
      <td class="mono tl-rtt">${h.ms.map(t).join(" ")}</td></tr>`).join("");
    const sum = !j.running && tr.reached ? `<p class="desc tl-sum">reached in ${tr.hops.length} hop${tr.hops.length > 1 ? "s" : ""}</p>` : "";
    return `<table class="tl-table">${rows}</table>${sum}`;
  }

  function renderDNS(j) {
    const d = j.dns;
    if (!d) return "";
    const rows = d.answers.map((a) => `<tr><td class="mono"><b>${esc(a.type)}</b></td>
      <td class="mono tl-recs">${a.error ? `<span class="desc">${esc(a.error)}</span>`
        : a.records.length ? a.records.map(show).join("<br>") : '<span class="desc">none</span>'}</td>
      <td class="mono desc">${t(a.ms)}</td></tr>`).join("");
    return `<p class="desc tl-sum">server ${show(d.server)}</p><table class="tl-table">${rows}</table>`;
  }

  function renderHTTP(j) {
    const h = j.http;
    if (!h) return "";
    const cls = (s) => (s >= 500 ? "bad-text" : s >= 400 ? "warn-text" : s >= 300 ? "" : "ok-text");
    const hops = h.hops.map((x) => `<tr><td class="mono"><b class="${cls(x.status)}">${x.status}</b></td>
      <td class="mono tl-recs">${show(x.url)}</td><td class="mono desc">${t(x.ms)}</td></tr>`).join("");
    const tm = h.timing || {};
    const phases = [["dns", tm.dns], ["connect", tm.connect], ["tls", tm.tls], ["wait", tm.wait]]
      .filter(([, v]) => v > 0).map(([k, v]) => `${k} ${t(v)}`).join(" · ");
    if (!h.status) { // failed or still running: show how far it got
      const got = j.running || !phases ? "" : `<p class="desc tl-sum">${h.remote ? `${show(h.remote)} · ` : ""}${phases}</p>`;
      return `<table class="tl-table">${hops}</table>${got}`;
    }
    const size = h.bytes >= 1048576 ? "≥ 1 MiB" : h.bytes >= 1024 ? `${(h.bytes / 1024).toFixed(1)} KiB` : `${h.bytes} B`;
    const kv = [
      ["status", `<b class="${cls(h.status)}">${h.status}</b> ${esc(h.proto)}`],
      ["time", `${t(tm.total)} <span class="desc">${phases}</span>`],
      ["server", esc(h.server || "—")],
      ["type", esc(h.contentType || "—")],
      ["size", size],
      ["address", show(h.remote)],
    ];
    if (h.tls) {
      const c = h.tls;
      const days = c.daysLeft < 0 ? `<span class="bad-text">expired ${-c.daysLeft} days ago</span>`
        : `<span class="${c.daysLeft < 14 ? "warn-text" : ""}">${c.daysLeft} days left</span>`;
      kv.push(
        ["tls", `${esc(c.version)} <span class="desc">${esc(c.cipher)}</span>${c.old ? ' <span class="warn-text">old TLS only</span>' : ""}`],
        ["certificate", `${c.verified ? '<span class="ok-text">valid</span>' : `<span class="bad-text">not trusted</span> <span class="desc">${esc(c.verifyError)}</span>`}
          · ${esc(c.subject || "—")} <span class="desc">by ${esc(c.issuer || "?")}</span>`],
        ["expires", `${new Date(c.notAfter * 1000).toLocaleDateString()} · ${days}`],
      );
      if (c.names.length) kv.push(["names", `<span class="tl-recs">${c.names.map(esc).join(", ")}</span>`]);
    }
    return `${h.note ? `<p class="desc tl-sum">${show(h.note)}</p>` : ""}<table class="tl-table">${hops}</table>
      <dl class="tl-kv">${kv.map(([k, v]) => `<dt>${k}</dt><dd class="mono">${v}</dd>`).join("")}</dl>`;
  }

  function renderSpeed(j) {
    const s = j.speed;
    if (!s) return "";
    const num = (v) => (v < 10 ? v.toFixed(1) : Math.round(v));
    const tile = (label, main, sub, on) =>
      `<div class="sp-tile${on ? " on" : ""}"><div class="desc">${label}</div><div class="sp-num mono">${main}</div><div class="desc">${sub}</div></div>`;
    const dir = (label, d, phase) => {
      const on = j.running && s.phase === phase;
      const v = on && d.live ? d.live : d.mbps;
      const main = v ? `${num(v)} <small>Mbit/s</small>` : on ? "…" : "—";
      const sub = d.runs.length ? `${d.runs.length} transfer${d.runs.length > 1 ? "s" : ""}${d.cpu ? ` · Pi CPU ${d.cpu}%` : ""}` : "";
      return tile(label, main, sub, on);
    };
    const lat = s.pings.length ? `${num(s.latencyMs)} <small>ms</small>` : j.running ? "…" : "—";
    const tiles = `<div class="sp-tiles">
      ${tile("Latency", lat, s.pings.length ? `jitter ${num(s.jitterMs)} ms · ${s.pings.length} samples` : "", j.running && s.phase === "latency")}
      ${dir("Download", s.down, "download")}
      ${dir("Upload", s.up, "upload")}</div>`;
    const notes = [];
    const cpu = Math.max(s.down.cpu, s.up.cpu);
    if (cpu >= 85 && !j.running) notes.push(`<span class="warn-text">limited by the Pi</span>: its CPU was ${cpu}% busy during the transfers, so the line is probably faster than this. Latency is not affected.`);
    if (s.bytesUsed) notes.push(`used ${(s.bytesUsed / 1e6).toFixed(1)} MB of data`);
    return tiles + (notes.length ? `<p class="desc tl-sum">${notes.join(" · ")}</p>` : "");
  }

  window.zrnoNetTools = { mount, open, load: poll, render };
})();

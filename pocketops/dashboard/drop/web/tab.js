"use strict";
// PocketDrop tab: send files and text to the Pi, get them on another
// device. Loaded by the core UI (app.js) via window.zrno.
(() => {
  const { esc, getJSON, bytes } = window.zrno;
  const sec = document.getElementById("drop");
  sec.innerHTML = `
    <article class="card" id="dr-zone">
      <div class="dr-pick">
        <label class="dr-btn" for="dr-input">Choose files</label>
        <input type="file" id="dr-input" multiple hidden>
        <span class="desc dr-hint">or drop them here</span>
      </div>
      <ul class="dr-queue" id="dr-queue"></ul>
      <details class="dr-text">
        <summary>Send text or a link</summary>
        <textarea id="dr-note" rows="4" placeholder="Paste text or a link; it is saved as a .txt file"></textarea>
        <button type="button" id="dr-save" class="dr-btn small">Save as text</button>
      </details>
    </article>
    <article class="card">
      <h2>Files</h2>
      <div class="dr-bar"><i id="dr-used"></i></div>
      <p class="desc dr-space" id="dr-space"></p>
      <ul class="dr-files" id="dr-files"></ul>
      <pre class="dr-view" id="dr-view" hidden></pre>
      <p class="desc dr-note">Files stay on the Pi until you delete them. Anyone with the dashboard password can see them.
        Works on the Pi's own Wi-Fi with no internet.</p>
    </article>`;

  const $ = (s) => sec.querySelector(s);
  const XH = { "X-Zrno": "1" };
  const url = (name) => "api/drop/files/" + encodeURIComponent(name);
  let data = { files: [], used: 0, quota: 0, maxUpload: 0 };
  const queue = []; // {file, li, xhr}
  let uploading = false;

  function ago(t) {
    const s = Date.now() / 1000 - t;
    if (s < 60) return "just now";
    if (s < 3600) return `${Math.floor(s / 60)} min ago`;
    if (s < 86400) return `${Math.floor(s / 3600)} h ago`;
    return new Date(t * 1000).toLocaleDateString();
  }

  async function load() {
    try { data = await getJSON("api/drop/files"); } catch { return; }
    render();
  }

  function render() {
    const pct = data.quota ? Math.min(100, (100 * data.used) / data.quota) : 0;
    $("#dr-used").style.width = pct + "%";
    $("#dr-space").textContent = `${bytes(data.used)} of ${bytes(data.quota)} used · room for ${bytes(data.maxUpload)} more`;
    $("#dr-files").innerHTML = data.files.length ? data.files.map((f) => `
      <li>
        ${f.image ? `<img class="dr-thumb" loading="lazy" alt="" src="${url(f.name)}?inline=1&v=${f.mtime}">`
          : `<span class="dr-thumb dr-ext">${esc((f.name.split(".").pop() || "").slice(0, 4))}</span>`}
        <div class="dr-meta">
          <a class="dr-name" href="${url(f.name)}" download="${esc(f.name)}">${esc(f.name)}</a>
          <span class="desc">${bytes(f.size)} · ${ago(f.mtime)}</span>
        </div>
        <div class="dr-acts">
          ${/\.txt$/i.test(f.name) && f.size <= 65536 ? `<button type="button" data-show="${esc(f.name)}">Show</button>` : ""}
          <a class="dr-act" href="${url(f.name)}" download="${esc(f.name)}">Download</a>
          <button type="button" data-del="${esc(f.name)}" class="dr-del">Delete</button>
        </div>
      </li>`).join("") : `<li class="desc dr-empty">Nothing here yet.</li>`;
  }

  // ---------- upload: one file at a time (the Pi Zero's Wi-Fi is the limit) ----------
  function add(files) {
    for (const file of files) {
      const li = document.createElement("li");
      li.innerHTML = `<span class="dr-qname">${esc(file.name)}</span><span class="desc dr-qstate">waiting · ${bytes(file.size)}</span>
        <div class="dr-bar"><i></i></div><button type="button" class="dr-cancel" title="Cancel">✕</button>`;
      const job = { file, li };
      li.querySelector(".dr-cancel").onclick = () => {
        if (job.xhr) job.xhr.abort();
        else { queue.splice(queue.indexOf(job), 1); li.remove(); }
      };
      $("#dr-queue").append(li);
      queue.push(job);
    }
    next();
  }

  function next() {
    if (uploading || !queue.length) return;
    const job = queue.shift();
    const { file, li } = job;
    const state = li.querySelector(".dr-qstate"), bar = li.querySelector(".dr-bar i");
    const done = (msg, cls) => {
      uploading = false;
      state.textContent = msg;
      li.className = cls;
      li.querySelector(".dr-cancel").remove();
      if (cls === "ok") setTimeout(() => li.remove(), 4000);
      load();
      next();
    };
    if (file.size > data.maxUpload) { uploading = true; done(`too big: room for ${bytes(data.maxUpload)}`, "bad"); return; }

    uploading = true;
    const xhr = (job.xhr = new XMLHttpRequest());
    const t0 = Date.now();
    xhr.open("PUT", url(file.name));
    xhr.setRequestHeader("X-Zrno", "1");
    xhr.upload.onprogress = (e) => {
      if (!e.lengthComputable) return;
      const s = (Date.now() - t0) / 1000;
      bar.style.width = (100 * e.loaded) / e.total + "%";
      state.textContent = `${bytes(e.loaded)} of ${bytes(e.total)}${s > 1 ? ` · ${bytes(e.loaded / s)}/s` : ""}`;
    };
    xhr.onload = () => {
      if (xhr.status === 201) {
        const f = JSON.parse(xhr.responseText);
        done(f.name === file.name ? "sent" : `sent as ${f.name}`, "ok");
      } else done(xhr.responseText.trim() || `failed (${xhr.status})`, "bad");
    };
    xhr.onerror = () => done("connection lost", "bad");
    xhr.onabort = () => done("cancelled", "bad");
    xhr.send(file);
  }

  $("#dr-input").onchange = (e) => { add(e.target.files); e.target.value = ""; };
  const zone = $("#dr-zone");
  zone.ondragover = (e) => { e.preventDefault(); zone.classList.add("over"); };
  zone.ondragleave = () => zone.classList.remove("over");
  zone.ondrop = (e) => { e.preventDefault(); zone.classList.remove("over"); add(e.dataTransfer.files); };

  $("#dr-save").onclick = () => {
    const text = $("#dr-note").value;
    if (!text.trim()) return;
    const d = new Date(), p = (n) => String(n).padStart(2, "0");
    const name = `text ${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}${p(d.getMinutes())}.txt`;
    add([new File([text], name, { type: "text/plain" })]);
    $("#dr-note").value = "";
  };

  // ---------- file actions ----------
  $("#dr-files").onclick = async (e) => {
    const del = e.target.dataset.del, show = e.target.dataset.show;
    if (del && confirm(`Delete ${del}?`)) {
      await fetch(url(del), { method: "DELETE", headers: XH });
      if ($("#dr-view").dataset.name === del) $("#dr-view").hidden = true;
      load();
    }
    if (show) {
      const v = $("#dr-view");
      if (!v.hidden && v.dataset.name === show) { v.hidden = true; return; }
      const r = await fetch(url(show), { cache: "no-store" });
      v.textContent = await r.text(); // as text: never as HTML
      v.dataset.name = show;
      v.hidden = false;
      v.scrollIntoView({ block: "nearest" });
    }
  };

  window.zrno.tab("drop", { load });
})();

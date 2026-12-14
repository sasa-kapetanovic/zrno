"use strict";
// zrno login page. The view the user wanted (#ops/logs, …) survives the
// trip: the server's redirect to /login keeps the browser's #fragment.
(async () => {
  const $ = (s) => document.querySelector(s);
  const home = () => location.replace("./" + location.hash);
  // already logged in (e.g. back button): straight to the dashboard
  if ((await fetch("api/session", { cache: "no-store" }).catch(() => ({}))).ok) return home();

  $("#user").value = localStorage.getItem("zrno-user") || "";
  ($("#user").value ? $("#pass") : $("#user")).focus();

  $("#login").onsubmit = async (e) => {
    e.preventDefault();
    const msg = $("#msg"), go = $("#go");
    msg.textContent = "";
    go.disabled = true;
    try {
      const r = await fetch("api/login", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-Zrno": "1" },
        body: JSON.stringify({ user: $("#user").value.trim(), password: $("#pass").value }),
      });
      if (r.ok) {
        localStorage.setItem("zrno-user", $("#user").value.trim());
        return home();
      }
      msg.textContent = (await r.text()).trim() || `failed (${r.status})`;
      $("#pass").select();
    } catch {
      msg.textContent = "can't reach the Pi";
    } finally {
      go.disabled = false;
    }
  };
})();

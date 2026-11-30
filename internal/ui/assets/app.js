(function () {
  "use strict";
  const $ = (id) => document.getElementById(id);
  let sinceTunnels = 0;
  let sinceRequests = 0;
  let sinceEvents = 0;
  let lastSeq = 0;
  const maxRows = 400;

  const fmtBytes = (n) => {
    n = Number(n) || 0;
    const u = ["Б", "КБ", "МБ", "ГБ"];
    let i = 0;
    while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
    return n.toFixed(i === 0 ? 0 : 1) + " " + u[i];
  };
  const fmtTime = (s) => {
    if (!s) return "";
    const d = new Date(s);
    return isNaN(d) ? s : d.toLocaleTimeString("ru-RU", { hour12: false });
  };
  const el = (tag, cls, text) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (text !== undefined) e.textContent = text;
    return e;
  };
  const pill = (cls, text) => el("span", "pill " + cls, text);

  // Единая точка запросов: истёкшая сессия уводит на форму входа.
  async function api(url) {
    const r = await fetch(url, { cache: "no-store" });
    if (r.status === 401) {
      const next = encodeURIComponent(window.location.pathname + window.location.search);
      window.location.href = "/login?next=" + next;
      throw new Error("требуется вход");
    }
    return r;
  }

  async function loadSession() {
    const r = await api("/api/session");
    if (!r.ok) return;
    const s = await r.json();
    $("who").textContent = s.user;
  }

  function statusClass(code) {
    if (code >= 500) return "status-5";
    if (code >= 400) return "status-4";
    if (code >= 300) return "status-3";
    return "status-2";
  }

  async function loadStats() {
    const r = await api("/api/stats");
    if (!r.ok) throw new Error("stats " + r.status);
    const s = await r.json();
    $("version").textContent = "v" + s.version;
    $("counters").innerHTML = "";
    const add = (label, value) => {
      const d = el("div");
      d.append(label + " ");
      d.append(el("b", null, String(value)));
      $("counters").append(d);
    };
    add("uptime", Math.floor(s.uptimeSec / 60) + "м");
    add("туннелей", s.tunnels);
    add("запросов", s.stats.requests);
    add("ошибок", s.stats.status4xx + s.stats.status5xx);
    add("байт ↓", fmtBytes(s.stats.bytesOut));
    add("байт ↑", fmtBytes(s.stats.bytesIn));
    if (s.dropped) add("потеряно событий", s.dropped);
    const dot = $("dot");
    dot.className = "dot " + (s.configError ? "warn" : "ok");
    const banner = $("banner");
    if (s.configError) {
      banner.textContent = "Ошибка записи tunnels.yml: " + s.configError;
      banner.classList.remove("hidden");
    } else {
      banner.classList.add("hidden");
    }
  }

  async function loadTunnels() {
    const r = await api("/api/tunnels");
    if (!r.ok) throw new Error("tunnels " + r.status);
    const data = await r.json();
    const tbody = document.querySelector("#tunnels tbody");
    tbody.innerHTML = "";
    const filter = $("filter");
    const current = filter.value;
    const names = new Set();
    for (const t of data.tunnels) {
      names.add(t.name);
      const tr = el("tr");
      const name = el("td");
      name.append(el("b", null, t.name));
      tr.append(name);
      const urlCell = el("td");
      const a = el("a", null, t.url);
      a.href = t.url;
      a.target = "_blank";
      a.rel = "noreferrer";
      urlCell.append(a);
      tr.append(urlCell);
      tr.append(el("td", "muted", t.local));
      const st = el("td");
      st.append(pill(t.inGrace ? "warn" : "ok", t.inGrace ? "grace" : "connected"));
      if (t.auth) st.append(" ", pill("", "auth"));
      tr.append(st);
      tr.append(el("td", "num", String(t.stats.requests)));
      tr.append(el("td", "num", String(t.stats.status4xx + t.stats.status5xx)));
      tr.append(el("td", "num", (t.stats.avgMs || 0).toFixed(0) + "/" + (t.stats.p95Ms || 0).toFixed(0)));
      tr.append(el("td", "num", fmtBytes(t.stats.bytesOut)));
      tbody.append(tr);
    }
    $("no-tunnels").classList.toggle("hidden", data.tunnels.length > 0);
    for (const option of Array.from(filter.options)) {
      if (option.value && !names.has(option.value)) option.remove();
    }
    for (const n of names) {
      if (!Array.from(filter.options).some((o) => o.value === n)) {
        const o = el("option", null, n);
        o.value = n;
        filter.append(o);
      }
    }
    filter.value = current;
  }

  async function loadRequests() {
    if (!$("live").checked) return;
    const tunnel = $("filter").value;
    const url = "/api/requests?since=" + sinceRequests + "&limit=200" + (tunnel ? "&tunnel=" + encodeURIComponent(tunnel) : "");
    const r = await api(url);
    if (!r.ok) return;
    const data = await r.json();
    sinceRequests = data.next;
    const tbody = document.querySelector("#requests tbody");
    for (const rec of data.requests) {
      if (rec.seq <= lastSeq) continue;
      lastSeq = rec.seq;
      const tr = el("tr");
      tr.append(el("td", "muted", fmtTime(rec.ts)));
      tr.append(el("td", null, rec.tunnel || ""));
      tr.append(el("td", null, rec.method));
      tr.append(el("td", null, rec.path));
      const status = el("td", "num " + statusClass(rec.status), String(rec.status));
      tr.append(status);
      tr.append(el("td", "num", (rec.durMs || 0).toFixed(1)));
      tr.append(el("td", "num", fmtBytes(rec.respBytes)));
      tr.append(el("td", "muted", rec.ip || ""));
      tbody.prepend(tr);
    }
    while (tbody.children.length > maxRows) tbody.lastChild.remove();
  }

  async function loadEvents() {
    const r = await api("/api/events?since=" + sinceEvents + "&limit=100");
    if (!r.ok) return;
    const data = await r.json();
    sinceEvents = data.next;
    const list = $("events");
    for (const ev of data.events) {
      const li = el("li");
      li.append(el("span", "muted", fmtTime(ev.ts) + " "));
      li.append(el("b", null, ev.kind));
      if (ev.tunnel) li.append(" " + ev.tunnel);
      if (ev.owner) li.append(" (" + ev.owner + ")");
      if (ev.message) li.append(" — " + ev.message);
      list.prepend(li);
    }
    while (list.children.length > 200) list.lastChild.remove();
  }

  $("clear").addEventListener("click", () => {
    document.querySelector("#requests tbody").innerHTML = "";
  });
  $("filter").addEventListener("change", () => {
    document.querySelector("#requests tbody").innerHTML = "";
    sinceRequests = 0;
    lastSeq = 0;
  });

  async function tick() {
    try {
      await Promise.all([loadStats(), loadTunnels()]);
      await loadRequests();
      await loadEvents();
    } catch (e) {
      $("dot").className = "dot";
    }
  }

  loadSession();
  tick();
  setInterval(tick, 2000);
})();

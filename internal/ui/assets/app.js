(function () {
  "use strict";
  const $ = (id) => document.getElementById(id);
  let sinceRequests = 0;
  let sinceEvents = 0;
  let lastSeq = 0;
  let csrf = "";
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
  const btn = (text, onClick, cls) => {
    const b = el("button", "small " + (cls || ""), text);
    b.type = "button";
    b.addEventListener("click", onClick);
    return b;
  };

  let errTimer = null;
  function showOpNotice(message, ok) {
    const box = $("op-error");
    box.textContent = message;
    box.className = "banner" + (ok ? " ok" : "");
    if (errTimer) clearTimeout(errTimer);
    errTimer = setTimeout(() => box.classList.add("hidden"), ok ? 4000 : 7000);
  }
  function showOpError(message) {
    showOpNotice(message, false);
  }
  function clearOpError() {
    $("op-error").classList.add("hidden");
  }

  // Единая точка запросов: CSRF для изменяющих методов, редирект на вход по 401.
  async function api(url, opts) {
    opts = opts || {};
    opts.cache = "no-store";
    opts.headers = Object.assign({}, opts.headers || {});
    if (opts.method && opts.method !== "GET") opts.headers["X-CSRF-Token"] = csrf;
    const r = await fetch(url, opts);
    if (r.status === 401) {
      const next = encodeURIComponent(window.location.pathname + window.location.search);
      window.location.href = "/login?next=" + next;
      throw new Error("требуется вход");
    }
    return r;
  }

  async function send(url, method, body) {
    const r = await api(url, {
      method,
      headers: { "Content-Type": "application/json" },
      body: body === undefined ? undefined : JSON.stringify(body),
    });
    const data = await r.json().catch(() => ({}));
    if (!r.ok) throw new Error(data.error || ("HTTP " + r.status));
    return data;
  }

  async function loadSession() {
    const r = await api("/api/session");
    if (!r.ok) return;
    const s = await r.json();
    $("who").textContent = s.user;
    csrf = s.csrfToken || "";
  }

  function copyButton(value, label) {
    const b = btn(label || "копировать", async () => {
      try {
        await navigator.clipboard.writeText(value);
        b.textContent = "скопировано";
        setTimeout(() => { b.textContent = label || "копировать"; }, 1500);
      } catch (e) {
        showOpError("буфер обмена недоступен — скопируйте вручную");
      }
    });
    return b;
  }

  function showToken(owner, token) {
    const box = $("token-out");
    box.className = "secret";
    box.innerHTML = "";
    box.append(el("div", "secret-title", "Токен клиента «" + owner + "» (показывается один раз)"));
    box.append(el("code", "secret-value", token));
    const row = el("div", "secret-actions");
    row.append(copyButton(token));
    row.append(el("span", "muted", "Сервер хранит только SHA-256 токена."));
    box.append(row);
    box.append(el("div", "muted", "На ноутбуке: export TFW_TOKEN=" + token + " && tfw 3000"));
  }

  function showUserSecret(d) {
    const box = $("user-out");
    box.className = "secret";
    box.innerHTML = "";
    box.append(el("div", "secret-title", "Секрет TOTP для «" + d.name + "» (показывается один раз)"));
    box.append(el("code", "secret-value", d.totpSecret));
    const row = el("div", "secret-actions");
    row.append(copyButton(d.totpSecret));
    if (d.otpauth) {
      const a = el("a", "otpauth", "otpauth-ссылка");
      a.href = d.otpauth;
      row.append(a);
      row.append(copyButton(d.otpauth, "копировать ссылку"));
    }
    box.append(row);
    if (d.qr) {
      const img = el("img", "qr");
      img.src = d.qr;
      img.alt = "QR для authenticator";
      box.append(img);
    }
    box.append(el("div", "muted", "Добавьте в 1Password/authenticator: TOTP, SHA1, 6 цифр, 30 секунд."));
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
    add("клиентов", s.users);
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
      tr.append(el("td", "owner", t.owner || "—"));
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

  async function loadTokens() {
    const r = await api("/api/tokens");
    if (!r.ok) return;
    const data = await r.json();
    const tbody = document.querySelector("#tokens tbody");
    tbody.innerHTML = "";
    for (const t of data.tokens) {
      const tr = el("tr");
      tr.append(el("td", null, t.owner));
      tr.append(el("td", "num", t.maxTunnels ? String(t.maxTunnels) : "общий"));
      const cell = el("td", "chips");
      if (!t.tunnels || t.tunnels.length === 0) {
        cell.append(el("span", "muted", "—"));
      } else {
        for (const n of t.tunnels) cell.append(pill("ok", n));
      }
      tr.append(cell);
      const actions = el("td", "actions");
      actions.append(btn("лимит", () => editLimit(t)));
      actions.append(btn("ротировать", () => rotateToken(t.owner)));
      actions.append(btn("удалить", () => deleteToken(t.owner), "danger"));
      tr.append(actions);
      tbody.append(tr);
    }
    $("tokens-empty").classList.toggle("hidden", data.tokens.length > 0);
  }

  async function createToken() {
    clearOpError();
    const owner = $("token-owner").value.trim();
    const max = parseInt($("token-max").value || "0", 10) || 0;
    try {
      const d = await send("/api/tokens", "POST", { owner: owner, maxTunnels: max });
      $("token-owner").value = "";
      $("token-max").value = "";
      showToken(d.owner, d.token);
      await loadTokens();
    } catch (e) {
      showOpError(e.message);
    }
  }

  async function editLimit(t) {
    clearOpError();
    const answer = window.prompt("Лимит туннелей для «" + t.owner + "» (0 — общий лимит сервера)", String(t.maxTunnels || 0));
    if (answer === null) return;
    const max = parseInt(answer, 10);
    if (isNaN(max) || max < 0) { showOpError("лимит должен быть неотрицательным числом"); return; }
    try {
      await send("/api/tokens/" + encodeURIComponent(t.owner), "POST", { maxTunnels: max });
      await loadTokens();
    } catch (e) {
      showOpError(e.message);
    }
  }

  async function rotateToken(owner) {
    clearOpError();
    if (!window.confirm("Выпустить новый токен для «" + owner + "»? Старый перестанет работать, его туннели закроются.")) return;
    try {
      const d = await send("/api/tokens/" + encodeURIComponent(owner) + "/rotate", "POST", {});
      showToken(owner, d.token);
      await loadTunnels();
      await loadTokens();
    } catch (e) {
      showOpError(e.message);
    }
  }

  async function deleteToken(owner) {
    clearOpError();
    if (!window.confirm("Удалить клиента «" + owner + "» и отозвать токен? Активные туннели закроются.")) return;
    try {
      await send("/api/tokens/" + encodeURIComponent(owner), "DELETE");
      await loadTunnels();
      await loadTokens();
    } catch (e) {
      showOpError(e.message);
    }
  }

  async function loadUsers() {
    const r = await api("/api/users");
    if (!r.ok) return;
    const data = await r.json();
    const tbody = document.querySelector("#users tbody");
    tbody.innerHTML = "";
    for (const u of data.users) {
      const tr = el("tr");
      tr.append(el("td", null, u.name));
      tr.append(el("td", null, u.twoFactor ? "включена" : "нет"));
      const actions = el("td", "actions");
      actions.append(btn("пароль", () => changePassword(u.name)));
      actions.append(btn("новый TOTP", () => resetTOTP(u.name)));
      actions.append(btn("удалить", () => deleteUser(u.name), "danger"));
      tr.append(actions);
      tbody.append(tr);
    }
    const readonly = !!data.readonly;
    $("users-readonly").classList.toggle("hidden", !readonly);
    for (const id of ["user-name", "user-pass", "user-create"]) {
      $(id).disabled = readonly;
    }
    if (readonly) {
      const rows = tbody.querySelectorAll("button");
      rows.forEach((b) => { b.disabled = true; });
    }
  }

  async function createUser() {
    clearOpError();
    const name = $("user-name").value.trim();
    const password = $("user-pass").value;
    try {
      const d = await send("/api/users", "POST", { name: name, password: password });
      $("user-name").value = "";
      $("user-pass").value = "";
      showUserSecret(d);
      await loadUsers();
    } catch (e) {
      showOpError(e.message);
    }
  }

  async function changePassword(name) {
    clearOpError();
    const password = window.prompt("Новый пароль для «" + name + "» (минимум 8 символов, без ':' и ',')");
    if (password === null) return;
    try {
      await send("/api/users/" + encodeURIComponent(name) + "/password", "POST", { password: password });
      showOpNotice("пароль для «" + name + "» обновлён", true);
    } catch (e) {
      showOpError(e.message);
    }
  }

  async function resetTOTP(name) {
    clearOpError();
    if (!window.confirm("Выпустить новый секрет TOTP для «" + name + "»? Старый код перестанет работать.")) return;
    try {
      showUserSecret(await send("/api/users/" + encodeURIComponent(name) + "/totp", "POST", {}));
    } catch (e) {
      showOpError(e.message);
    }
  }

  async function deleteUser(name) {
    clearOpError();
    if (!window.confirm("Удалить учётку «" + name + "»? Её сессии будут закрыты.")) return;
    try {
      await send("/api/users/" + encodeURIComponent(name), "DELETE");
      await loadUsers();
    } catch (e) {
      showOpError(e.message);
    }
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

  function statusClass(code) {
    if (code >= 500) return "status-5";
    if (code >= 400) return "status-4";
    if (code >= 300) return "status-3";
    return "status-2";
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
  $("token-create").addEventListener("click", createToken);
  $("user-create").addEventListener("click", createUser);
  $("token-owner").addEventListener("keydown", (e) => { if (e.key === "Enter") createToken(); });
  $("user-pass").addEventListener("keydown", (e) => { if (e.key === "Enter") createUser(); });

  async function tick() {
    try {
      await loadSession();
      await Promise.all([loadStats(), loadTunnels()]);
      await loadTokens();
      await loadUsers();
      await loadRequests();
      await loadEvents();
    } catch (e) {
      $("dot").className = "dot";
    }
  }

  tick();
  setInterval(tick, 3000);
})();

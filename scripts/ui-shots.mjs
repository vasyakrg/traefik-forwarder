// Скриншоты админки tfwd через Chrome DevTools Protocol.
//
// Запускается из scripts/ui-shots.sh: стенд (tfwd + клиенты tfw + фейковые
// апстримы) уже поднят, здесь только вход по паролю и TOTP, обход вкладок и
// съёмка. Нужен Node.js 21+ (встроенный WebSocket) и Chrome/Chromium.
//
// Переменные: BASE, DEMO_DOMAIN, UI_USER, UI_PASS, UI_TOTP, OUT, SHOT_WIDTH,
// MAX_H, CHROME, CDP_PORT.
import { spawn, execFile } from "node:child_process";
import { mkdirSync, writeFileSync } from "node:fs";
import crypto from "node:crypto";

const BASE = process.env.BASE || "http://tunnels.dev.example.com:18080";
const DOMAIN = process.env.DEMO_DOMAIN || "dev.example.com";
const USER = process.env.UI_USER || "admin";
const PASS = process.env.UI_PASS || "demo-pass";
const SECRET = process.env.UI_TOTP || "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ";
const OUT = process.env.OUT || "docs/img";
const PORT = Number(process.env.CDP_PORT || 19322);
const W = Number(process.env.SHOT_WIDTH || 1400);
const MAX_H = Number(process.env.MAX_H || 820);
const CHROME = process.env.CHROME || "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome";
const TABS = ["tunnels", "access", "requests", "events"];

// TOTP (RFC 6238, SHA-1, 30 c, 6 цифр) — чтобы не зависеть от tfwd totp.
const b32 = (s) => {
  const a = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567";
  let bits = "";
  for (const ch of s.replace(/=+$/, "").toUpperCase()) {
    const i = a.indexOf(ch);
    if (i < 0) throw new Error("неверный base32");
    bits += i.toString(2).padStart(5, "0");
  }
  const bytes = [];
  for (let i = 0; i + 8 <= bits.length; i += 8) bytes.push(parseInt(bits.slice(i, i + 8), 2));
  return Buffer.from(bytes);
};
const totp = () => {
  const ctr = Buffer.alloc(8);
  ctr.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 1000 / 30)));
  const mac = crypto.createHmac("sha1", b32(SECRET)).update(ctr).digest();
  const off = mac[mac.length - 1] & 0x0f;
  return String((mac.readUInt32BE(off) & 0x7fffffff) % 1e6).padStart(6, "0");
};

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// Живой трафик: лента «Запросы» собирается из событий после открытия страницы.
const BURST = [
  ["app", "/api/session"], ["app", "/api/tunnels"], ["app", "/assets/main.css"],
  ["app", "/api/orders?limit=20"], ["app", "/favicon.ico"],
  ["orders", "/v1/items"], ["orders", "/v1/items/42"], ["orders", "/v1/orders"],
  ["orders", "/v1/unknown"], ["orders", "/boom"],
  ["docs", "/guide/intro"], ["metrics", "/metrics"],
];
function curl(args) {
  return new Promise((res) => execFile("curl", args, () => res()));
}
async function burst() {
  for (const [name, path] of BURST) {
    const args = ["-s", "-o", "/dev/null", "-H", "Host: " + name + "." + DOMAIN, BASE + path];
    if (name === "docs" && path.startsWith("/guide")) args.push("-u", "user:pass");
    await curl(args);
  }
  await curl(["-s", "-o", "/dev/null", "-X", "POST", "-H", "Host: orders." + DOMAIN, "-d", "{\"id\":9}", BASE + "/v1/orders"]);
  await curl(["-s", "-o", "/dev/null", "-H", "Host: docs." + DOMAIN, BASE + "/"]); // 401 — для цвета
}

const chrome = spawn(CHROME, [
  "--headless=new",
  "--remote-debugging-port=" + PORT,
  "--user-data-dir=" + (process.env.PROFILE || "/tmp/tfw-ui-shots-profile"),
  "--hide-scrollbars",
  "--no-first-run",
  "--no-default-browser-check",
  "--disable-extensions",
  // В песочницах/CI Chrome не стартует с родным sandbox и GPU.
  "--no-sandbox",
  "--disable-gpu",
  "--force-color-profile=srgb",
  // Локальный стенд на loopback: без этого Chrome режет запрос к 127.0.0.1.
  "--disable-features=LocalNetworkAccessChecks",
  "--host-resolver-rules=MAP *." + DOMAIN + ":18080 127.0.0.1:18080",
  "about:blank",
], { stdio: "ignore" });

let ws, nextId = 1;
const pending = new Map();
function send(method, params) {
  const id = nextId++;
  ws.send(JSON.stringify({ id: id, method: method, params: params || {} }));
  return new Promise((res, rej) => pending.set(id, { res: res, rej: rej, method: method }));
}

async function connect() {
  for (let i = 0; i < 100; i++) {
    try {
      const list = await (await fetch("http://127.0.0.1:" + PORT + "/json/list")).json();
      const page = list.find((t) => t.type === "page");
      if (page) {
        ws = new WebSocket(page.webSocketDebuggerUrl);
        await new Promise((res, rej) => { ws.onopen = res; ws.onerror = () => rej(new Error("WebSocket не открылся")); });
        ws.onclose = () => {
          for (const [id, p] of pending) { p.rej(new Error("CDP закрыт: " + p.method)); pending.delete(id); }
        };
        ws.onmessage = (ev) => {
          const msg = JSON.parse(ev.data);
          if (msg.id && pending.has(msg.id)) {
            const p = pending.get(msg.id);
            pending.delete(msg.id);
            if (msg.error) p.rej(new Error(p.method + ": " + msg.error.message));
            else p.res(msg.result);
          }
        };
        return;
      }
    } catch (e) {}
    await sleep(200);
  }
  throw new Error("не удалось подключиться к Chrome DevTools");
}

async function evaluate(expr) {
  const r = await send("Runtime.evaluate", { expression: expr, awaitPromise: true, returnByValue: true });
  if (r.exceptionDetails) {
    const d = r.exceptionDetails.exception && r.exceptionDetails.exception.description;
    throw new Error(expr.slice(0, 60) + ": " + (d || r.exceptionDetails.text));
  }
  return r.result.value;
}

async function waitFor(expr, label, ms) {
  const t0 = Date.now();
  while (Date.now() - t0 < (ms || 20000)) {
    if (await evaluate(expr).catch(() => false)) return;
    await sleep(120);
  }
  throw new Error("не дождались: " + label);
}

try {
  mkdirSync(OUT, { recursive: true });
  await connect();
  await send("Page.enable");
  await send("Runtime.enable");
  await send("Emulation.setDeviceMetricsOverride", { width: W, height: 1000, deviceScaleFactor: 2, mobile: false });
  await send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: "dark" }] });

  await send("Page.navigate", { url: BASE + "/login" });
  await waitFor("location.pathname === '/login' && document.readyState === 'complete'", "страница входа");
  await sleep(300);

  const status = await evaluate("fetch('/login', {method: 'POST', redirect: 'manual', headers: {'Content-Type': 'application/x-www-form-urlencoded'}, body: new URLSearchParams({user: " + JSON.stringify(USER) + ", pass: " + JSON.stringify(PASS) + ", code: " + JSON.stringify(totp()) + "})}).then(r => r.status)");
  if (status !== 303 && status !== 0) throw new Error("вход не удался, статус " + status);

  await send("Page.navigate", { url: BASE + "/" });
  await waitFor("document.querySelectorAll('#tunnels tbody tr').length > 0", "таблица туннелей");
  await waitFor("document.getElementById('who').textContent.length > 0", "имя админа");
  await sleep(400);

  const files = [];
  for (const tab of TABS) {
    if (tab === "requests") await burst();
    await evaluate("document.querySelector('[data-tab=" + JSON.stringify(tab) + "]').click()");
    await sleep(800);
    if (tab === "access") await waitFor("document.querySelectorAll('#tokens tbody tr').length > 0", "таблица токенов");
    if (tab === "requests") await waitFor("document.querySelectorAll('#requests tbody tr').length >= 10", "лента запросов");
    if (tab === "events") await waitFor("document.querySelectorAll('#events li').length > 0", "лента событий");
    await sleep(600);

    const h = await evaluate("Math.ceil(Math.max.apply(null, Array.from(document.querySelectorAll('[data-panel]')).filter(function(p){return !p.hidden;}).map(function(p){return p.getBoundingClientRect().bottom;})) + 20)");
    // Без cap лента запросов растягивает снимок на несколько экранов.
    const capH = Math.max(300, Math.min(h, MAX_H));
    const shot = await send("Page.captureScreenshot", {
      format: "png", fromSurface: true,
      clip: { x: 0, y: 0, width: W, height: capH, scale: 1 },
    });
    const path = OUT + "/ui-" + tab + ".png";
    writeFileSync(path, Buffer.from(shot.data, "base64"));
    files.push({ tab: tab, path: path, height: capH });
  }
  console.log(JSON.stringify(files));
} finally {
  try { ws && ws.close(); } catch (e) {}
  chrome.kill("SIGKILL");
}

// Game Server Panel: a small single-page app with no build step.
// All agent calls go through the panel at /panel/api/agents/{host}/api/v1/...
"use strict";

// ---------- DOM helpers ----------

function h(tag, attrs, ...children) {
  const el = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v === undefined || v === null || v === false) continue;
      if (k.startsWith("on")) el.addEventListener(k.slice(2), v);
      else if (k === "class") el.className = v;
      else if (k === "style") el.style.cssText = v; // CSSOM: allowed by the CSP, unlike style attributes
      else if (k === "value") el.value = v;
      else if (k === "checked") el.checked = !!v;
      else if (k === "disabled") el.disabled = !!v;
      else el.setAttribute(k, v === true ? "" : v);
    }
  }
  append(el, children);
  return el;
}
function append(el, children) {
  for (const c of children.flat(Infinity)) {
    if (c === undefined || c === null || c === false) continue;
    el.append(c instanceof Node ? c : document.createTextNode(String(c)));
  }
  return el;
}
function clear(el) { while (el.firstChild) el.removeChild(el.firstChild); return el; }
const enc = encodeURIComponent;

// ---------- formatting ----------

function fmtBytes(n) {
  if (!n && n !== 0) return "";
  const u = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i === 0 ? n : n.toFixed(n < 10 ? 1 : 0)) + " " + u[i];
}
function fmtDuration(s) {
  if (!s) return "";
  const d = Math.floor(s / 86400), hh = Math.floor(s % 86400 / 3600), m = Math.floor(s % 3600 / 60);
  if (d) return `${d}d ${hh}h`;
  if (hh) return `${hh}h ${m}m`;
  if (m) return `${m}m`;
  return `${Math.floor(s)}s`;
}
function fmtTime(t) {
  if (!t) return "";
  const d = new Date(t);
  return d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}
function fmtClock(t) {
  return new Date(t).toLocaleTimeString(undefined, { hour12: false });
}
const STATE_LABEL = {
  not_installed: "Not installed", installing: "Installing", stopped: "Stopped", starting: "Starting",
  running: "Running", stopping: "Stopping", crashed: "Crashed", restoring: "Restoring",
};
function stateBadge(state) {
  return h("span", { class: "badge " + state }, STATE_LABEL[state] || state);
}

// ---------- toasts and dialogs ----------

function toast(msg, isError) {
  const t = h("div", { class: "toast" + (isError ? " error" : ""), role: isError ? "alert" : "status" }, msg);
  document.getElementById("toasts").append(t);
  setTimeout(() => t.remove(), isError ? 7000 : 3500);
}

function modal(build) {
  return new Promise((resolve) => {
    const bg = h("div", { class: "modal-bg" });
    const box = h("div", { class: "modal", role: "dialog", "aria-modal": "true" });
    const close = (v) => { bg.remove(); document.removeEventListener("keydown", onKey); resolve(v); };
    const onKey = (e) => { if (e.key === "Escape") close(null); };
    document.addEventListener("keydown", onKey);
    bg.addEventListener("mousedown", (e) => { if (e.target === bg) close(null); });
    build(box, close);
    bg.append(box);
    document.body.append(bg);
    const f = box.querySelector("input, button.primary, button.danger");
    if (f) f.focus();
  });
}

function confirmBox(title, text, okLabel, danger) {
  return modal((box, close) => {
    append(box, [
      h("h2", null, title),
      h("p", null, text),
      h("div", { class: "row" },
        h("button", { onclick: () => close(false) }, "Cancel"),
        h("button", { class: danger ? "danger solid" : "primary", onclick: () => close(true) }, okLabel)),
    ]);
  });
}

// ---------- API ----------

class ApiError extends Error {
  constructor(status, msg) { super(msg); this.status = status; }
}

async function api(method, path, body) {
  const opts = { method, headers: { "X-Panel-Request": "1" }, credentials: "same-origin" };
  if (body !== undefined) {
    opts.headers["Content-Type"] = "application/json";
    opts.body = JSON.stringify(body);
  }
  let res;
  try {
    res = await fetch(path, opts);
  } catch (e) {
    throw new ApiError(0, "Cannot reach the panel. Check your connection.");
  }
  if (res.status === 401 && !path.startsWith("/panel/api/login") && !path.startsWith("/panel/api/setup")) {
    state.user = null;
    route();
    throw new ApiError(401, "Your session ended. Please sign in again.");
  }
  if (res.status === 204) return null;
  const text = await res.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { /* not JSON */ }
  if (!res.ok) throw new ApiError(res.status, (data && data.error) || `Request failed (${res.status})`);
  return data;
}
const agentPath = (host, p) => `/panel/api/agents/${enc(host)}/api/v1${p}`;
const agentApi = (host, method, p, body) => api(method, agentPath(host, p), body);

// ---------- app state and routing ----------

const state = { user: null, version: "", setupNeeded: false, setupAllowed: false };
let cleanups = [];
function onCleanup(fn) { cleanups.push(fn); }
function runCleanups() { cleanups.forEach((f) => { try { f(); } catch { /* ignore */ } }); cleanups = []; }
function every(ms, fn) { const id = setInterval(fn, ms); onCleanup(() => clearInterval(id)); }

const app = document.getElementById("app");

async function start() {
  try {
    const s = await api("GET", "/panel/api/session");
    state.version = s.version;
    state.setupNeeded = s.setup_needed;
    state.setupAllowed = s.setup_allowed;
    state.user = s.signed_in ? s.user : null;
  } catch (e) {
    clear(app).append(h("div", { class: "boot" }, e.message));
    return;
  }
  window.addEventListener("hashchange", route);
  route();
}

function route() {
  runCleanups();
  if (!state.user) {
    return state.setupNeeded ? setupPage() : loginPage();
  }
  const parts = (location.hash.replace(/^#\/?/, "") || "").split("/").map(decodeURIComponent);
  const page = parts[0] || "";
  const pages = {
    "": () => serversPage(),
    "new": () => newServerPage(new URLSearchParams(location.hash.split("?")[1] || "").get("host")),
    "server": () => serverPage(parts[1], parts[2], (parts[3] || "console").split("?")[0]),
    "hosts": () => hostsPage(),
    "network": () => networkPage(parts[1]),
    "users": () => usersPage(),
    "account": () => accountPage(),
  };
  const fn = pages[page.split("?")[0]];
  if (!fn) { location.hash = "#/"; return; }
  fn();
}

function shell(active, ...content) {
  const link = (href, label, key) => h("a", { href, class: active === key ? "active" : "" }, label);
  const main = h("main", { class: "main" }, content);
  clear(app).append(
    h("header", { class: "topbar" },
      h("a", { class: "brand", href: "#/" }, h("div", { class: "logo" }), h("span", null, "Game Server Panel")),
      h("nav", { class: "nav" },
        link("#/", "Servers", "servers"),
        link("#/hosts", "Hosts", "hosts"),
        link("#/network", "Network", "network"),
        link("#/users", "Users", "users")),
      h("div", { class: "usermenu" },
        h("a", { href: "#/account", class: "btn small", title: "Account" }, state.user),
        h("button", { class: "small", onclick: logout }, "Sign out"))),
    main);
  return main;
}

async function logout() {
  try { await api("POST", "/panel/api/logout"); } catch { /* ignore */ }
  state.user = null;
  location.hash = "#/";
  route();
}

// ---------- sign-in and setup ----------

function authCard(title, subtitle, form) {
  clear(app).append(h("div", { class: "auth" },
    h("div", null,
      h("div", { class: "brand" }, h("div", { class: "logo" }), "Game Server Panel"),
      h("div", { class: "card" }, h("div", { class: "card-body" },
        h("h2", null, title), subtitle ? h("p", { class: "muted" }, subtitle) : null, form)),
      h("p", { class: "muted small", style: "text-align:center" }, state.version ? `gsagent ${state.version}` : ""))));
}

function loginPage() {
  const err = h("div", { class: "error-box hidden" });
  const user = h("input", { name: "username", autocomplete: "username", required: true });
  const pass = h("input", { name: "password", type: "password", autocomplete: "current-password", required: true });
  const btn = h("button", { class: "primary", type: "submit" }, "Sign in");
  const form = h("form", {
    onsubmit: async (e) => {
      e.preventDefault();
      btn.disabled = true;
      err.classList.add("hidden");
      try {
        const r = await api("POST", "/panel/api/login", { username: user.value, password: pass.value });
        state.user = r.user;
        route();
      } catch (ex) {
        err.textContent = ex.message;
        err.classList.remove("hidden");
        btn.disabled = false;
        pass.select();
      }
    },
  }, err,
  h("div", { class: "field" }, h("label", null, "Username"), user),
  h("div", { class: "field" }, h("label", null, "Password"), pass),
  btn);
  authCard("Sign in", null, form);
  user.focus();
}

function setupPage() {
  if (!state.setupAllowed) {
    authCard("No users yet", null, h("div", null,
      h("p", null, "Create the first panel user on the machine running the panel:"),
      h("pre", { class: "note mono" }, "gsagent user add admin"),
      h("p", { class: "muted" }, "It prints a password you can change after signing in. Then reload this page.")));
    return;
  }
  const err = h("div", { class: "error-box hidden" });
  const code = h("input", { name: "code", autocomplete: "off", placeholder: "ABCD-1234", required: true });
  const user = h("input", { name: "username", autocomplete: "username", value: "admin", required: true });
  const pass = h("input", { name: "password", type: "password", autocomplete: "new-password", required: true, minlength: "8" });
  const pass2 = h("input", { name: "password2", type: "password", autocomplete: "new-password", required: true });
  const btn = h("button", { class: "primary", type: "submit" }, "Create account");
  const form = h("form", {
    onsubmit: async (e) => {
      e.preventDefault();
      err.classList.add("hidden");
      if (pass.value !== pass2.value) {
        err.textContent = "The passwords don't match.";
        err.classList.remove("hidden");
        return;
      }
      btn.disabled = true;
      try {
        const r = await api("POST", "/panel/api/setup", { code: code.value, username: user.value, password: pass.value });
        state.user = r.user;
        state.setupNeeded = false;
        location.hash = "#/";
        route();
        toast("Welcome! Your admin account is ready.");
      } catch (ex) {
        err.textContent = ex.message;
        err.classList.remove("hidden");
        btn.disabled = false;
      }
    },
  }, err,
  h("div", { class: "field" }, h("label", null, "Setup code"), code,
    h("div", { class: "help" }, "Printed in the console where gsagent is running.")),
  h("div", { class: "field" }, h("label", null, "Username"), user),
  h("div", { class: "field" }, h("label", null, "Password"), pass, h("div", { class: "help" }, "At least 8 characters.")),
  h("div", { class: "field" }, h("label", null, "Repeat password"), pass2),
  btn);
  authCard("Set up the panel", "Create the first admin account.", form);
  code.focus();
}

// ---------- servers list ----------

async function loadHosts() {
  return api("GET", "/panel/api/agents");
}

function serverActions(host, s, after) {
  const act = async (action, label) => {
    try {
      await agentApi(host, "POST", `/servers/${enc(s.id)}/${action}`);
      toast(`${label}: ${s.name}`);
    } catch (e) { toast(e.message, true); }
    after && after();
  };
  const st = s.state;
  const out = [];
  if (st === "stopped" || st === "crashed") out.push(h("button", { class: "small", onclick: () => act("start", "Starting") }, "Start"));
  if (st === "running" || st === "starting") out.push(h("button", { class: "small", onclick: () => act("stop", "Stopping") }, "Stop"));
  if (st === "not_installed") out.push(h("button", { class: "small", onclick: () => act("install", "Installing") }, "Install"));
  return out;
}

function portsText(s) {
  return (s.ports || []).map((p) => `${p.port}/${p.protocol}`).join(", ");
}

// Players online as "3 / 10", or null when the server is not running.
// Older agents send no players field.
function playersText(s) {
  const p = s.players;
  if (!p) return null;
  if (!p.supported) return "unknown";
  if (p.online === null || p.online === undefined) return p.error ? "unknown" : "checking…";
  return p.max ? `${p.online} / ${p.max}` : String(p.online);
}

function playersCell(s) {
  const t = playersText(s);
  if (t === null) return h("span", { class: "muted" }, "–");
  const p = s.players;
  const title = !p.supported ? "This game has no way to ask for its player count"
    : p.error ? "Last check failed: " + p.error
    : (p.names || []).join(", ");
  return h("span", { class: t === "unknown" || t === "checking…" ? "muted" : "", title }, t);
}

// The address players should use first: the private network or VPS relay
// when one is set up and working, otherwise the home network address.
function primaryAddress(s) {
  const list = (s.addresses || []).filter((a) => a.ok && a.address);
  return list[0] || null;
}

function addressSummary(s) {
  const a = primaryAddress(s);
  if (a) return h("span", { class: "mono", title: a.label }, a.address);
  return h("span", { class: "mono muted" }, portsText(s));
}

function serversPage() {
  const main = shell("servers",
    h("div", { class: "page-head" }, h("h1", null, "Servers"), h("div", { class: "spacer" }),
      h("a", { class: "btn primary", href: "#/new" }, "+ New server")));
  const body = h("div", null, h("div", { class: "card" }, h("div", { class: "empty" }, "Loading…")));
  main.append(body);
  let hosts = [];
  let alive = true;
  onCleanup(() => { alive = false; });

  async function refreshHosts() {
    try { hosts = await loadHosts(); } catch (e) { if (e.status !== 401) toast(e.message, true); }
  }
  async function refresh() {
    const lists = await Promise.all(hosts.map(async (a) => {
      if (!a.online) return { host: a, error: a.error };
      try { return { host: a, servers: await agentApi(a.id, "GET", "/servers") }; } catch (e) { return { host: a, error: e.message }; }
    }));
    if (!alive) return;
    render(lists);
  }
  function render(lists) {
    clear(body);
    if (!lists.length) {
      body.append(h("div", { class: "card" }, h("div", { class: "empty" },
        h("h3", null, "No hosts yet"), h("p", null, "Add a machine running gsagent on the Hosts page."),
        h("a", { class: "btn primary", href: "#/hosts" }, "Add a host"))));
      return;
    }
    const multi = lists.length > 1;
    for (const { host, servers, error } of lists) {
      const block = h("section", { class: "host-block" });
      if (multi || error) {
        block.append(h("div", { class: "host-title" },
          h("h2", null, host.name),
          h("span", { class: "badge " + (host.online ? "online" : "offline") }, host.online ? "Online" : "Offline"),
          host.system ? h("span", { class: "muted small" }, `${host.system.hostname} · ${host.system.os}/${host.system.arch}`) : null));
      }
      if (error) {
        block.append(h("div", { class: "card" }, h("div", { class: "card-body" }, h("div", { class: "error-box" }, error),
          h("a", { href: "#/hosts" }, "Check the host settings"))));
      } else if (!servers.length) {
        block.append(h("div", { class: "card" }, h("div", { class: "empty" },
          h("h3", null, "No servers yet"), h("p", null, "Create a game server from a template, or add one that is already installed."),
          h("a", { class: "btn primary", href: "#/new?host=" + enc(host.id) }, "+ New server"))));
      } else {
        const rows = servers.map((s) => h("tr", null,
          h("td", { class: "name-cell" },
            h("a", { href: `#/server/${enc(host.id)}/${enc(s.id)}` }, s.name),
            h("div", { class: "muted" }, s.template_name || s.template)),
          h("td", null, stateBadge(s.state)),
          h("td", { class: "hide-sm" }, addressSummary(s)),
          h("td", null, playersCell(s)),
          h("td", { class: "hide-sm" }, fmtDuration(s.uptime_seconds)),
          h("td", { class: "hide-sm" }, fmtBytes(s.memory_bytes)),
          h("td", { class: "actions" }, serverActions(host.id, s, refresh),
            h("a", { class: "btn small", href: `#/server/${enc(host.id)}/${enc(s.id)}` }, "Open"))));
        block.append(h("div", { class: "card table-wrap" }, h("table", null,
          h("thead", null, h("tr", null, h("th", null, "Server"), h("th", null, "State"),
            h("th", { class: "hide-sm" }, "Address"), h("th", null, "Players"), h("th", { class: "hide-sm" }, "Uptime"),
            h("th", { class: "hide-sm" }, "Memory"), h("th", null))),
          h("tbody", null, rows))));
      }
      body.append(block);
    }
  }
  (async () => { await refreshHosts(); await refresh(); })();
  every(4000, refresh);
  every(30000, refreshHosts);
}

// ---------- settings form (create and edit) ----------

// secretInput is a masked password field. The value shows only after the
// admin clicks View (or holds it, on a touch screen) and hides again as soon
// as the pointer leaves the field or focus moves away. On a saved server the
// value is not in the page at all until View fetches it from the agent.
// opts: { isSet, reveal: async () => value }.
function secretInput(s, value, opts) {
  const id = "set-" + s.key;
  const fetchable = !!(opts && opts.reveal);
  const isSet = fetchable ? !!opts.isSet : !!value;
  let loaded = !fetchable, dirty = false, shown = false;
  const input = h("input", { id, type: "password", value: fetchable ? "" : (value ?? ""), autocomplete: "new-password",
    spellcheck: "false", autocapitalize: "off", placeholder: isSet ? "•••••••• (set)" : "No password" });
  const view = h("button", { type: "button", class: "secret-view", "aria-controls": id, "aria-pressed": "false",
    title: "Shows the password until the pointer leaves the field" }, "View");
  const clearBtn = fetchable && isSet ? h("button", { type: "button", class: "link secret-clear" }, "Remove password") : null;
  const wrap = h("div", { class: "secret-input" }, input, view);
  function hide() {
    shown = false;
    input.type = "password";
    view.setAttribute("aria-pressed", "false");
  }
  let loading = null;
  async function show() {
    shown = true;
    if (!loaded && !dirty) {
      // Not disabling the button: that would move focus and hide again.
      loading = loading || opts.reveal();
      try {
        const v = await loading;
        if (!dirty) input.value = v;
        loaded = true;
      } catch (ex) {
        toast(ex.message, true);
        shown = false;
      } finally {
        loading = null;
      }
    }
    if (!shown) return; // the pointer left while the value was loading
    input.type = "text";
    view.setAttribute("aria-pressed", "true");
  }
  input.addEventListener("input", () => { dirty = true; });
  // Mouse and keyboard: click View to show. Touch: show while held.
  let touch = false; // some browsers' click events carry no pointerType
  view.addEventListener("pointerdown", (e) => { touch = e.pointerType === "touch"; if (touch) show(); });
  view.addEventListener("click", () => { if (!touch) show(); touch = false; });
  for (const ev of ["pointerup", "pointercancel"]) view.addEventListener(ev, (e) => { if (e.pointerType === "touch") hide(); });
  wrap.addEventListener("mouseleave", hide);
  wrap.addEventListener("focusout", (e) => { if (!wrap.contains(e.relatedTarget)) hide(); });
  document.addEventListener("visibilitychange", hide);
  onCleanup(() => document.removeEventListener("visibilitychange", hide));
  if (clearBtn) clearBtn.addEventListener("click", () => {
    hide();
    input.value = "";
    dirty = true;
    loaded = true;
    input.placeholder = "No password (save to apply)";
    clearBtn.remove();
  });
  return {
    el: h("div", { class: "field" }, h("label", { for: id }, s.label || s.key), wrap, clearBtn,
      s.description ? h("div", { class: "help" }, s.description) : null),
    get: () => input.value,
    secret: true,
    // changed reports whether the admin typed or removed a password.
    changed: () => dirty,
  };
}

function settingInput(s, value, opts) {
  if (s.type === "password") return secretInput(s, value, opts);
  const id = "set-" + s.key;
  const val = value ?? s.default ?? "";
  if (s.type === "bool") {
    const input = h("input", { type: "checkbox", id, checked: val === "true" });
    return { el: h("div", { class: "check" }, input, h("div", null, h("label", { for: id }, h("strong", null, s.label || s.key)),
      s.description ? h("div", { class: "help" }, s.description) : null)), get: () => input.checked ? "true" : "false" };
  }
  let input;
  if (s.type === "select") {
    input = h("select", { id }, (s.options || []).map((o) => h("option", { value: o }, o)));
    input.value = val;
  } else {
    input = h("input", { id, type: s.type === "int" ? "number" : "text", value: val, placeholder: s.default || "" });
  }
  return { el: h("div", { class: "field" }, h("label", { for: id }, s.label || s.key), input,
    s.description ? h("div", { class: "help" }, s.description) : null), get: () => input.value };
}

// buildSettingsForm builds the settings fields. For a saved server pass
// secrets: { set: [keys with a value], reveal: async (key) => value }, so
// password fields load their value only when the admin clicks View.
function buildSettingsForm(tpl, current, secrets) {
  const fields = {};
  const bools = [], others = [];
  for (const s of tpl.settings || []) {
    const opts = secrets ? { isSet: (secrets.set || []).includes(s.key), reveal: () => secrets.reveal(s.key) } : undefined;
    const f = settingInput(s, current ? current[s.key] : undefined, opts);
    fields[s.key] = f;
    (s.type === "bool" ? bools : others).push(f.el);
  }
  return { el: h("div", null, h("div", { class: "form-grid" }, others), bools), fields };
}

function buildPortsForm(tpl, current) {
  const inputs = {};
  const els = (tpl.ports || []).map((p) => {
    const input = h("input", { type: "number", min: "1", max: "65535", value: current ? current[p.name] : "", placeholder: current ? "" : `auto (${p.default})` });
    inputs[p.name] = input;
    return h("div", { class: "field" }, h("label", null, `${p.name} port (${p.protocol || "tcp"})`), input,
      p.description ? h("div", { class: "help" }, p.description) : null);
  });
  return {
    el: h("div", { class: "form-grid" }, els),
    get: () => {
      const out = {};
      for (const [k, i] of Object.entries(inputs)) if (i.value) out[k] = parseInt(i.value, 10);
      return out;
    },
  };
}

// ---------- new server ----------

async function newServerPage(preHost) {
  const main = shell("servers",
    h("div", { class: "crumb" }, h("a", { href: "#/" }, "Servers"), " / New"),
    h("div", { class: "page-head" }, h("h1", null, "New server")));
  const body = h("div", { class: "stack" }, h("div", { class: "muted" }, "Loading…"));
  main.append(body);
  let hosts;
  try { hosts = (await loadHosts()).filter((a) => a.online); } catch (e) { clear(body).append(h("div", { class: "error-box" }, e.message)); return; }
  if (!hosts.length) {
    clear(body).append(h("div", { class: "card" }, h("div", { class: "empty" }, h("h3", null, "No host is online"),
      h("a", { href: "#/hosts" }, "Check your hosts"))));
    return;
  }
  const hostSel = h("select", null, hosts.map((a) => h("option", { value: a.id }, a.name)));
  if (preHost && hosts.some((a) => a.id === preHost)) hostSel.value = preHost;
  const pickBox = h("div");
  const formBox = h("div");
  let templates = [];
  let source = "new"; // "new": install a fresh copy; "existing": use a game already on the host

  const sourceModes = [
    { id: "new", title: "Install a new server", text: "Pick a game and the agent downloads and installs it." },
    { id: "existing", title: "Use a game that is already installed", text: "Point the agent at the game's folder on the host. Nothing is downloaded or moved." },
  ].map((m) => {
    const radio = h("input", { type: "radio", name: "source", value: m.id, checked: m.id === source });
    const label = h("label", { class: "mode" + (m.id === source ? " selected" : "") }, radio, h("div", null, h("strong", null, m.title), h("span", { class: "muted small" }, m.text)));
    radio.addEventListener("change", () => {
      source = m.id;
      sourceModes.forEach((x) => x.classList.toggle("selected", x === label));
      renderPicker();
    });
    return label;
  });

  async function loadTemplates() {
    clear(pickBox).append(h("div", { class: "muted" }, "Loading games…"));
    clear(formBox);
    try { templates = await agentApi(hostSel.value, "GET", "/templates"); } catch (e) { clear(pickBox).append(h("div", { class: "error-box" }, e.message)); return; }
    renderPicker();
  }

  function renderPicker() {
    clear(formBox);
    if (source === "existing") { existingPicker(); return; }
    const tplBox = h("div", { class: "templates" });
    const list = templates.filter((t) => t.id !== "custom");
    for (const t of list) {
      const b = h("button", { type: "button", class: "tpl", onclick: () => {
        tplBox.querySelectorAll(".tpl").forEach((x) => x.classList.remove("selected"));
        b.classList.add("selected");
        showForm(t);
      } }, h("strong", null, t.name), h("div", { class: "muted" }, t.description || t.id));
      tplBox.append(b);
    }
    clear(pickBox).append(h("h2", null, "Choose a game"), tplBox);
    if (list.length === 1) tplBox.firstChild.click();
  }

  function existingPicker() {
    const path = h("input", { placeholder: "e.g. D:\\Games\\Valheim Server or /opt/minecraft", spellcheck: "false" });
    const err = h("div", { class: "error-box hidden" });
    const look = h("button", { class: "primary", type: "submit" }, "Look at folder");
    const browse = h("button", { type: "button", onclick: async () => {
      const p = await folderPicker(hostSel.value, path.value.trim());
      if (p) { path.value = p; form.requestSubmit(); }
    } }, "Browse…");
    const form = h("form", { class: "card", onsubmit: async (e) => {
      e.preventDefault();
      err.classList.add("hidden");
      clear(formBox);
      look.disabled = true;
      try {
        const d = await agentApi(hostSel.value, "POST", "/detect", { path: path.value.trim() });
        path.value = d.path;
        const t = templates.find((x) => x.id === d.template);
        if (!t) throw new Error(`This host has no ${d.template} template. Update the agent.`);
        showForm(t, d);
      } catch (ex) {
        err.textContent = ex.status === 404 ? "This host's agent is too old to add existing games. Update it to v1.2 or later." : ex.message;
        err.classList.remove("hidden");
      }
      look.disabled = false;
    } }, h("div", { class: "card-body" }, err,
      h("div", { class: "field" }, h("label", null, "Game folder on the host"),
        h("div", { class: "row", style: "flex-wrap:nowrap" }, path, browse),
        h("div", { class: "help" }, "The folder the game's server is installed in. The agent recognises Minecraft and OpenTTD servers and lists the programs it finds for any other game.")),
      h("div", { class: "row" }, look)));
    clear(pickBox).append(form);
    path.focus();
  }

  // showForm shows the create form for template t. d is a detection result
  // for an existing install.
  function showForm(t, d) {
    const existing = !!d;
    const preset = existing ? d.settings || {} : {};
    const err = h("div", { class: "error-box hidden" });
    const name = h("input", { required: true, placeholder: "e.g. Survival", maxlength: "64", value: existing ? d.name : "" });
    const settings = buildSettingsForm(t, existing ? { ...defaultsOf(t), ...preset } : undefined);
    const ports = buildPortsForm(t, existing && d.ports && Object.keys(d.ports).length ? d.ports : undefined);
    const autoStart = h("input", { type: "checkbox", id: "auto-start" });
    const restart = h("input", { type: "checkbox", id: "restart", checked: true });
    const install = h("input", { type: "checkbox", id: "install", checked: true });
    const submit = h("button", { class: "primary", type: "submit" }, existing ? "Add server" : "Create server");
    const reqs = (t.requires || []).filter((r) => !(existing && preset[r.setting] === r.equals)).map((r) => h("div", { class: "warn-box small" }, r.message));
    const notes = existing ? (d.notes || []).map((n) => h("div", { class: "note small" }, n)) : [];
    let programs = null;
    if (existing && (d.programs || []).length > 1 && settings.fields.command) {
      const sel = h("select", null, d.programs.map((p) => h("option", { value: p }, p)));
      sel.addEventListener("change", () => {
        const isJar = /\.jar$/i.test(sel.value);
        setField(settings.fields.command, isJar ? "java" : sel.value);
        if (settings.fields.args) setField(settings.fields.args, isJar ? `-jar ${/\s/.test(sel.value) ? `"${sel.value}"` : sel.value}` : "");
      });
      programs = h("div", { class: "field" }, h("label", null, "Programs found in the folder"), sel,
        h("div", { class: "help" }, "Pick the server program to fill in \"Program to run\" below."));
    }
    const form = h("form", {
      onsubmit: async (e) => {
        e.preventDefault();
        err.classList.add("hidden");
        const set = {};
        for (const s of t.settings || []) {
          const v = settings.fields[s.key].get();
          if (v !== (s.default ?? "")) set[s.key] = v;
        }
        submit.disabled = true;
        try {
          const req = {
            name: name.value.trim(), template: t.id, settings: set, ports: ports.get(),
            auto_start: autoStart.checked, restart_on_crash: restart.checked, install: !existing && install.checked,
          };
          if (existing) req.install_dir = d.path;
          const s = await agentApi(hostSel.value, "POST", "/servers", req);
          toast(existing ? `Added ${s.name}` : `Created ${s.name}`);
          location.hash = `#/server/${enc(hostSel.value)}/${enc(s.id)}/console`;
        } catch (ex) {
          err.textContent = ex.message;
          err.classList.remove("hidden");
          submit.disabled = false;
          err.scrollIntoView({ block: "center" });
        }
      },
    },
    h("div", { class: "card" }, h("div", { class: "card-head" }, h("h2", { style: "margin:0" }, existing ? d.game || t.name : t.name),
      existing ? h("span", { class: "muted small mono" }, d.path) : null,
      t.website ? h("a", { href: t.website, target: "_blank", rel: "noopener noreferrer", class: "small" }, "Website") : null),
    h("div", { class: "card-body" }, err,
      notes.length || reqs.length ? h("div", { class: "stack", style: "margin-bottom:14px" }, notes, reqs) : null,
      h("div", { class: "field" }, h("label", null, "Server name"), name),
      programs,
      h("h3", null, "Settings"), settings.el,
      (t.ports || []).length ? [h("h3", null, "Ports"), h("p", { class: "muted small" }, existing ? "Use the ports the game is set up for. Empty picks a free port." : "Leave empty to pick a free port automatically."), ports.el] : null,
      h("h3", null, "Options"),
      existing ? null : h("div", { class: "check" }, install, h("label", { for: "install" }, "Download and install now")),
      h("div", { class: "check" }, autoStart, h("label", { for: "auto-start" }, "Start when the agent starts")),
      h("div", { class: "check" }, restart, h("label", { for: "restart" }, "Restart if it crashes")),
      h("div", { class: "row" }, submit))));
    clear(formBox).append(form);
    if (existing) form.scrollIntoView({ block: "start", behavior: "smooth" });
    name.focus({ preventScroll: existing });
  }

  hostSel.addEventListener("change", loadTemplates);
  append(clear(body), [
    hosts.length > 1 ? h("div", { class: "card" }, h("div", { class: "card-body" },
      h("div", { class: "field", style: "margin:0;max-width:360px" }, h("label", null, "Host"), hostSel))) : null,
    h("div", { class: "modes", role: "radiogroup" }, sourceModes),
    pickBox,
    formBox]);
  loadTemplates();
}

function defaultsOf(t) {
  const out = {};
  for (const s of t.settings || []) out[s.key] = s.default ?? "";
  return out;
}

function setField(f, v) {
  const input = f.el.querySelector("input, select");
  if (input) input.value = v;
}

// folderPicker lets the admin click through the host's folders. It resolves
// to the chosen path, or null.
function folderPicker(host, start) {
  return modal((box, close) => {
    box.style.maxWidth = "560px";
    const pathLabel = h("div", { class: "mono small", style: "word-break:break-all" });
    const list = h("div", { class: "folder-list" });
    const err = h("div", { class: "error-box hidden" });
    const choose = h("button", { class: "primary", disabled: true }, "Use this folder");
    let current = "";
    async function go(p) {
      err.classList.add("hidden");
      clear(list).append(h("div", { class: "muted small" }, "Loading…"));
      let r;
      try { r = await agentApi(host, "GET", "/browse?path=" + enc(p || "")); } catch (e) {
        clear(list); err.textContent = e.message; err.classList.remove("hidden"); return;
      }
      current = r.path || "";
      pathLabel.textContent = current || "This computer";
      choose.disabled = !current;
      clear(list);
      if (current) list.append(h("button", { type: "button", class: "folder", onclick: () => go(r.parent || "") }, "↑ Up"));
      for (const d of r.dirs) list.append(h("button", { type: "button", class: "folder", onclick: () => go(d.path) }, "📁 " + d.name));
      if (r.error) { err.textContent = r.error; err.classList.remove("hidden"); }
      else if (!r.dirs.length) list.append(h("div", { class: "muted small", style: "padding:8px" }, "No folders here."));
    }
    choose.addEventListener("click", () => close(current));
    append(box, [
      h("h2", null, "Choose the game folder"),
      pathLabel, err, list,
      h("div", { class: "row" }, h("button", { onclick: () => close(null) }, "Cancel"), choose),
    ]);
    go(start);
  });
}

// ---------- server page ----------

function serverPage(host, id, tab) {
  const base = `#/server/${enc(host)}/${enc(id)}`;
  const title = h("h1", null, id);
  const badge = h("span");
  const sub = h("div", { class: "sub" });
  const actions = h("div", { class: "row" });
  const tabs = [["console", "Console"], ["saves", "Saves"], ["settings", "Settings"], ["details", "Details"]];
  const content = h("div");
  shell("servers",
    h("div", { class: "crumb" }, h("a", { href: "#/" }, "Servers"), " / ", h("span", { class: "host-name" }, host)),
    h("div", { class: "page-head" }, h("div", null, h("div", { class: "row" }, title, badge), sub),
      h("div", { class: "spacer" }), actions),
    h("nav", { class: "tabs" }, tabs.map(([k, l]) => h("a", { href: `${base}/${k}`, class: tab === k ? "active" : "" }, l))),
    content);

  const ctx = { host, id, status: null, template: null, listeners: [] };
  let alive = true;
  onCleanup(() => { alive = false; });

  async function refresh() {
    try {
      const s = await agentApi(host, "GET", `/servers/${enc(id)}`);
      if (!alive) return;
      const changed = !ctx.status || ctx.status.state !== s.state;
      ctx.status = s;
      title.textContent = s.name;
      document.title = `${s.name} · Game Server Panel`;
      clear(badge).append(stateBadge(s.state));
      const addr = primaryAddress(s);
      const pt = playersText(s);
      append(clear(sub), [s.template_name || s.template,
        addr ? [" · ", h("code", null, addr.address)] : (s.ports && s.ports.length ? ` · port ${portsText(s)}` : ""),
        pt && pt !== "unknown" && pt !== "checking…" ? ` · ${pt} player${pt === "1" || pt.startsWith("1 /") ? "" : "s"} online` : ""]);
      if (changed) renderActions();
      ctx.listeners.forEach((f) => f(s, changed));
    } catch (e) {
      if (e.status === 404) { toast("That server no longer exists.", true); location.hash = "#/"; }
      else if (alive && e.status !== 401) clear(sub).append(h("span", { class: "badge offline" }, e.message));
    }
  }
  ctx.refresh = refresh;

  async function act(action, label, confirmText) {
    if (confirmText && !(await confirmBox(label + "?", confirmText, label, true))) return;
    try {
      await agentApi(host, "POST", `/servers/${enc(id)}/${action}`);
    } catch (e) { toast(e.message, true); }
    refresh();
  }
  function renderActions() {
    const st = ctx.status.state;
    const b = (label, fn, cls) => h("button", { class: cls || "", onclick: fn }, label);
    clear(actions);
    if (st === "not_installed") actions.append(b("Install", () => act("install", "Install"), "primary"));
    if (st === "installing") actions.append(b("Cancel install", () => act("cancel", "Cancel install")));
    if (st === "stopped" || st === "crashed") actions.append(b("Start", () => act("start", "Start"), "primary"));
    if (st === "running" || st === "starting") {
      actions.append(b("Stop", () => act("stop", "Stop")), b("Restart", () => act("restart", "Restart")));
    }
    if (st === "running" || st === "starting" || st === "stopping") {
      actions.append(b("Kill", () => act("kill", "Kill", "The game server is stopped immediately without saving. Use Stop for a clean shutdown."), "danger"));
    }
    if ((st === "stopped" || st === "crashed") && !ctx.status.install_dir) {
      actions.append(b(ctx.status.installed ? "Reinstall" : "Install", () => act("install", ctx.status.installed ? "Reinstall" : "Install",
        ctx.status.installed ? "Downloads the game files again (updating to the configured version). Saves and settings are kept." : null)));
    }
  }

  (async () => {
    await refresh();
    if (!ctx.status || !alive) return;
    try { ctx.template = await agentApi(host, "GET", `/templates/${enc(ctx.status.template)}`); } catch { ctx.template = null; }
    loadHostName();
    if (!alive) return;
    ({ console: consoleTab, saves: savesTab, settings: settingsTab, details: detailsTab }[tab] || consoleTab)(content, ctx);
  })();
  every(2500, refresh);

  async function loadHostName() {
    try {
      const hs = await loadHosts();
      const a = hs.find((x) => x.id === host);
      if (a) document.querySelectorAll(".host-name").forEach((e) => { e.textContent = a.name; });
    } catch { /* ignore */ }
  }
}

function consoleTab(el, ctx) {
  const out = h("pre", { class: "console", tabindex: "0", "aria-label": "Server console" });
  const input = h("input", { placeholder: "Type a console command and press Enter", autocomplete: "off", spellcheck: "false" });
  const send = h("button", { type: "submit" }, "Send");
  const live = h("span", { class: "badge" }, "Connecting");
  const follow = h("input", { type: "checkbox", id: "follow", checked: true });
  const history = [];
  let hIdx = 0;
  const form = h("form", {
    class: "console-input",
    onsubmit: async (e) => {
      e.preventDefault();
      const cmd = input.value.trim();
      if (!cmd) return;
      history.push(cmd);
      hIdx = history.length;
      input.value = "";
      try { await agentApi(ctx.host, "POST", `/servers/${enc(ctx.id)}/command`, { command: cmd }); } catch (ex) { toast(ex.message, true); }
    },
  }, input, send);
  input.addEventListener("keydown", (e) => {
    if (e.key === "ArrowUp" && hIdx > 0) { hIdx--; input.value = history[hIdx]; e.preventDefault(); }
    if (e.key === "ArrowDown") { hIdx = Math.min(history.length, hIdx + 1); input.value = history[hIdx] || ""; e.preventDefault(); }
  });
  const clearBtn = h("button", { class: "small", onclick: () => clear(out) }, "Clear view");
  append(el, [h("div", { class: "console-bar" }, live,
    h("label", { class: "row small", for: "follow" }, follow, "Follow output"), h("div", { class: "spacer" }), clearBtn), out, form]);

  function setEnabled(s) {
    const ok = s.state === "running" || s.state === "starting";
    input.disabled = send.disabled = !ok;
    input.placeholder = ok ? "Type a console command and press Enter" : "Start the server to send commands";
  }
  setEnabled(ctx.status);
  ctx.listeners.push((s) => setEnabled(s));

  let lastSeq = 0;
  const MAX_LINES = 2000;
  function addLine(l) {
    if (l.seq <= lastSeq) return;
    lastSeq = l.seq;
    const atBottom = out.scrollHeight - out.scrollTop - out.clientHeight < 40;
    out.append(h("div", { class: "l-" + l.stream }, h("span", { class: "t" }, fmtClock(l.time)), l.stream === "stdin" ? "> " + l.text : l.text));
    while (out.childElementCount > MAX_LINES) out.firstChild.remove();
    if (follow.checked && atBottom) out.scrollTop = out.scrollHeight;
  }

  let es = null;
  let retry = null;
  function connect() {
    es = new EventSource(agentPath(ctx.host, `/servers/${enc(ctx.id)}/logs/stream?lines=500`));
    es.addEventListener("open", () => { live.className = "badge online"; live.textContent = "Live"; });
    es.addEventListener("log", (e) => {
      try { addLine(JSON.parse(e.data)); } catch { /* ignore */ }
      if (follow.checked) out.scrollTop = out.scrollHeight;
    });
    es.addEventListener("error", () => {
      live.className = "badge offline";
      live.textContent = "Reconnecting";
      es.close();
      clearTimeout(retry);
      retry = setTimeout(connect, 3000);
    });
  }
  connect();
  onCleanup(() => { clearTimeout(retry); if (es) es.close(); });
  if (!input.disabled) input.focus();
}

function savesTab(el, ctx) {
  const t = ctx.template || {};
  const sv = t.saves || {};
  const exts = [...(sv.file_extensions || [])];
  if (sv.file_extensions_setting) {
    for (let e of String((ctx.status.settings || {})[sv.file_extensions_setting] || "").split(/[\s,;]+/)) {
      e = e.trim().toLowerCase();
      if (!e || e === "." || e === ".zip") continue;
      exts.push(e.startsWith(".") ? e : "." + e);
    }
  }
  const accept = [".zip", ...exts].join(",");
  const listBox = h("div", { class: "card table-wrap" }, h("div", { class: "empty" }, "Loading…"));
  const nameIn = h("input", { placeholder: "Optional name, e.g. Before the update", maxlength: "200" });
  const fileIn = h("input", { type: "file", accept, required: true });
  const upBtn = h("button", { class: "primary", type: "submit" }, "Upload");
  const prog = h("div", { class: "progress hidden" }, h("div"));
  const backupBtn = h("button", { onclick: backup }, "Back up now");
  const hint = [
    "Upload a .zip of the save folder",
    sv.marker ? ` (it is found by its ${sv.marker} file, so a zipped world folder works as is)` : "",
    exts.length ? `, or a single ${exts.join(" / ")} file` : "",
    ".",
  ].join("");

  append(el, [
    h("div", { class: "grid2" },
      h("div", { class: "card" }, h("div", { class: "card-body" },
        h("h2", null, "Upload a save"),
        h("form", { onsubmit: upload },
          h("div", { class: "field" }, h("label", null, "File"), fileIn, h("div", { class: "help" }, hint)),
          h("div", { class: "field" }, h("label", null, "Name"), nameIn),
          h("div", { class: "row" }, upBtn), prog))),
      h("div", { class: "card" }, h("div", { class: "card-body" },
        h("h2", null, "Back up and restore"),
        h("p", { class: "muted" }, "Back up the current save at any time, even while the server runs. To restore a save, stop the server first. The current save is backed up automatically before every restore, so a restore can be undone."),
        backupBtn))),
    h("h2", { style: "margin-top:22px" }, "Saves"),
    listBox,
  ]);

  async function load() {
    let saves;
    try { saves = await agentApi(ctx.host, "GET", `/servers/${enc(ctx.id)}/saves`); } catch (e) { clear(listBox).append(h("div", { class: "card-body" }, h("div", { class: "error-box" }, e.message))); return; }
    clear(listBox);
    if (!saves.length) { listBox.append(h("div", { class: "empty" }, "No saves yet. Upload one or back up the current save.")); return; }
    const stopped = ["stopped", "crashed"].includes(ctx.status.state);
    const kinds = { upload: "Uploaded", backup: "Backup", auto: "Auto backup" };
    listBox.append(h("table", null,
      h("thead", null, h("tr", null, h("th", null, "Name"), h("th", null, "Type"), h("th", { class: "hide-sm" }, "Size"), h("th", { class: "hide-sm" }, "Created"), h("th"))),
      h("tbody", null, saves.map((s) => h("tr", null,
        h("td", { class: "name-cell" }, h("strong", null, s.name), h("div", { class: "muted mono" }, s.filename)),
        h("td", null, h("span", { class: "badge plain" }, kinds[s.kind] || s.kind)),
        h("td", { class: "hide-sm" }, fmtBytes(s.size_bytes)),
        h("td", { class: "hide-sm" }, fmtTime(s.created_at)),
        h("td", { class: "actions" },
          h("a", { class: "btn small", href: agentPath(ctx.host, `/servers/${enc(ctx.id)}/saves/${enc(s.id)}/download`), download: s.filename }, "Download"),
          h("button", { class: "small", disabled: !stopped, title: stopped ? "" : "Stop the server to restore", onclick: () => restore(s) }, "Restore"),
          h("button", { class: "small danger", onclick: () => del(s) }, "Delete")))))));
  }
  async function restore(s) {
    if (!(await confirmBox("Restore this save?", `"${s.name}" replaces the server's current save. The current save is backed up first.`, "Restore"))) return;
    try {
      await agentApi(ctx.host, "POST", `/servers/${enc(ctx.id)}/saves/${enc(s.id)}/restore`);
      toast(`Restored ${s.name}`);
    } catch (e) { toast(e.message, true); }
    ctx.refresh(); load();
  }
  async function del(s) {
    if (!(await confirmBox("Delete this save?", `"${s.name}" is deleted permanently.`, "Delete", true))) return;
    try { await agentApi(ctx.host, "DELETE", `/servers/${enc(ctx.id)}/saves/${enc(s.id)}`); toast("Save deleted"); } catch (e) { toast(e.message, true); }
    load();
  }
  async function backup() {
    backupBtn.disabled = true;
    backupBtn.textContent = "Backing up…";
    try { const s = await agentApi(ctx.host, "POST", `/servers/${enc(ctx.id)}/saves/backup`, {}); toast(`Backed up as ${s.name}`); } catch (e) { toast(e.message, true); }
    backupBtn.disabled = false;
    backupBtn.textContent = "Back up now";
    load();
  }
  function upload(e) {
    e.preventDefault();
    const f = fileIn.files[0];
    if (!f) return;
    const fd = new FormData();
    if (nameIn.value.trim()) fd.append("name", nameIn.value.trim());
    fd.append("file", f);
    const xhr = new XMLHttpRequest();
    xhr.open("POST", agentPath(ctx.host, `/servers/${enc(ctx.id)}/saves`));
    xhr.setRequestHeader("X-Panel-Request", "1");
    const bar = prog.firstChild;
    prog.classList.remove("hidden");
    bar.style.width = "0";
    upBtn.disabled = true;
    xhr.upload.addEventListener("progress", (ev) => { if (ev.lengthComputable) bar.style.width = (ev.loaded / ev.total * 100).toFixed(1) + "%"; });
    xhr.addEventListener("loadend", () => {
      upBtn.disabled = false;
      prog.classList.add("hidden");
      let data = null;
      try { data = JSON.parse(xhr.responseText); } catch { /* ignore */ }
      if (xhr.status === 201) {
        toast(`Uploaded ${data ? data.name : f.name}`);
        fileIn.value = ""; nameIn.value = "";
        load();
      } else if (xhr.status === 401) {
        state.user = null; route();
      } else {
        toast((data && data.error) || `Upload failed (${xhr.status || "network error"})`, true);
      }
    });
    xhr.send(fd);
    onCleanup(() => { if (xhr.readyState !== 4) xhr.abort(); });
  }
  let lastState = ctx.status.state;
  ctx.listeners.push((s) => { if (s.state !== lastState) { lastState = s.state; load(); } });
  load();
}

function settingsTab(el, ctx) {
  const s = ctx.status;
  const t = ctx.template;
  const err = h("div", { class: "error-box hidden" });
  const name = h("input", { value: s.name, required: true, maxlength: "64" });
  const currentPorts = {};
  (s.ports || []).forEach((p) => { currentPorts[p.name] = p.port; });
  const settings = t ? buildSettingsForm(t, s.settings, {
    set: s.secrets_set || [],
    reveal: async (key) => (await agentApi(ctx.host, "GET", `/servers/${enc(ctx.id)}/secrets/${enc(key)}`)).value,
  }) : null;
  const ports = t ? buildPortsForm(t, currentPorts) : null;
  const autoStart = h("input", { type: "checkbox", id: "auto-start", checked: s.auto_start });
  const restart = h("input", { type: "checkbox", id: "restart", checked: s.restart_on_crash });
  const save = h("button", { class: "primary", type: "submit" }, "Save changes");
  const delBtn = h("button", { class: "danger", onclick: del }, "Delete server");
  append(el, [
    h("form", { class: "card", onsubmit: submit }, h("div", { class: "card-body" }, err,
      h("p", { class: "note" }, s.install_dir
        ? ["Changes apply the next time the server starts. This server runs the game installed in ", h("code", null, s.install_dir), "; update the game there yourself."]
        : "Changes apply the next time the server starts. After changing a version setting, reinstall the server."),
      h("div", { class: "field", style: "max-width:420px" }, h("label", null, "Server name"), name),
      settings ? [h("h3", null, "Settings"), settings.el] : h("div", { class: "error-box" }, "This server's template is missing on the host."),
      ports && (t.ports || []).length ? [h("h3", null, "Ports"), ports.el] : null,
      h("h3", null, "Options"),
      h("div", { class: "check" }, autoStart, h("label", { for: "auto-start" }, "Start when the agent starts")),
      h("div", { class: "check" }, restart, h("label", { for: "restart" }, "Restart if it crashes (up to 3 times in 10 minutes)")),
      h("div", { class: "row" }, save))),
    h("div", { class: "card" }, h("div", { class: "card-body" },
      h("h2", null, "Delete server"),
      h("p", { class: "muted" }, s.install_dir
        ? ["Removes the server from the agent with its stored saves and backups. The game folder ", h("code", null, s.install_dir), " and everything in it stays as it is. The server must be stopped."]
        : "Deletes the server with its game files, saves and backups. Download any saves you want to keep first. The server must be stopped."),
      delBtn)),
  ]);

  async function submit(e) {
    e.preventDefault();
    err.classList.add("hidden");
    const body = {};
    if (name.value.trim() !== s.name) body.name = name.value.trim();
    if (settings) {
      const changed = {};
      for (const def of t.settings || []) {
        const f = settings.fields[def.key];
        if (f.secret) {
          if (f.changed()) changed[def.key] = f.get();
          continue;
        }
        const v = f.get();
        if (v !== (s.settings[def.key] ?? def.default ?? "")) changed[def.key] = v;
      }
      if (Object.keys(changed).length) body.settings = changed;
    }
    if (ports) {
      const p = ports.get();
      const changed = {};
      for (const [k, v] of Object.entries(p)) if (v !== currentPorts[k]) changed[k] = v;
      if (Object.keys(changed).length) body.ports = changed;
    }
    if (autoStart.checked !== s.auto_start) body.auto_start = autoStart.checked;
    if (restart.checked !== s.restart_on_crash) body.restart_on_crash = restart.checked;
    if (!Object.keys(body).length) { toast("Nothing changed"); return; }
    save.disabled = true;
    try {
      const ns = await agentApi(ctx.host, "PATCH", `/servers/${enc(ctx.id)}`, body);
      Object.assign(s, ns);
      toast(["running", "starting"].includes(ns.state) ? "Saved. Restart the server to apply." : "Saved");
      ctx.refresh();
    } catch (ex) {
      err.textContent = ex.message;
      err.classList.remove("hidden");
    }
    save.disabled = false;
  }
  async function del() {
    const what = ctx.status.install_dir
      ? `The server and its stored saves and backups are deleted. The game folder ${ctx.status.install_dir} is not touched.`
      : "The server, its game files, saves and backups are deleted permanently.";
    if (!(await confirmBox(`Delete ${ctx.status.name}?`, what, "Delete server", true))) return;
    try {
      await agentApi(ctx.host, "DELETE", `/servers/${enc(ctx.id)}`);
      toast(`Deleted ${ctx.status.name}`);
      location.hash = "#/";
    } catch (e) { toast(e.message, true); }
  }
}

function detailsTab(el, ctx) {
  const box = h("div");
  const connect = h("div");
  el.append(connect, box);
  let legacy = null; // addresses from /network for agents older than v1.1
  if (!ctx.status.addresses) {
    agentApi(ctx.host, "GET", "/network").then((n) => {
      const how = { tailscale: "Tailscale", netbird: "NetBird", relay: "VPS relay" }[n.mode];
      if (!how) return;
      legacy = (n.addresses || []).filter((a) => a.server_id === ctx.id).map((a) => ({ ...a, kind: n.mode, label: how }));
      renderConnect(ctx.status);
    }).catch(() => { /* no access */ });
  }
  const kindHelp = {
    tailscale: "Players outside your home join your tailnet, then connect to:",
    netbird: "Players outside your home join your NetBird network, then connect to:",
    relay: "Players anywhere connect through your VPS relay. Your home IP stays hidden.",
    lan: "Players on the same network as this machine connect directly:",
  };
  function renderConnect(s) {
    if (connect.contains(document.activeElement)) return;
    const list = s.addresses || legacy || [];
    clear(connect);
    if (!list.length) return;
    const groups = [];
    for (const a of list) {
      let g = groups.find((x) => x.kind === a.kind);
      if (!g) groups.push(g = { kind: a.kind, label: a.label || a.kind, items: [] });
      g.items.push(a);
    }
    const local = groups.length === 1 && groups[0].kind === "lan";
    connect.append(h("div", { class: "card", style: "margin-bottom:16px" }, h("div", { class: "card-body" },
      h("h2", null, "How players connect"),
      groups.map((g) => h("div", { class: "connect-group" },
        h("h3", null, g.label),
        h("p", { class: "muted small" }, kindHelp[g.kind] || ""),
        g.items.map((a) => h("div", { class: "addr-row" },
          a.address ? addressCell(a) : h("span", { class: "small", style: "color:var(--danger)" }, a.error || "not available"),
          h("span", { class: "muted small" }, `${a.port_name} · ${a.protocol}`))))),
      h("p", { class: "muted small", style: "margin-bottom:0" },
        local ? "To let players outside your home join without opening ports, set up a private network or VPS relay on the " : "Change this on the ",
        h("a", { href: `#/network/${enc(ctx.host)}` }, "Network page"), "."))));
  }
  function playersBlock(s) {
    const p = s.players;
    if (!p) return h("p", { class: "muted" }, s.addresses || s.players !== undefined ? "Shown while the server is running." : "This host's agent is too old to report players. Update it to v1.1 or later.");
    if (!p.supported) return h("p", { class: "muted" }, "This game has no way for the agent to ask how many players are online.");
    return [
      h("div", { class: "players-count" }, playersText(s), p.online !== null && p.online !== undefined ? h("span", { class: "muted small" }, " online") : null),
      (p.names || []).length ? h("ul", { class: "player-list" }, p.names.map((n) => h("li", null, n))) : null,
      p.online > (p.names || []).length && (p.names || []).length ? h("p", { class: "muted small" }, "The game only lists some of the names.") : null,
      p.error ? h("p", { class: "small", style: "color:var(--danger)" }, "Last check failed: " + p.error) : null,
      p.checked_at ? h("p", { class: "muted small", style: "margin-bottom:0" }, "Checked " + fmtClock(p.checked_at)) : null,
    ];
  }
  function render(s) {
    const row = (k, v) => (v === undefined || v === null || v === "") ? null : [h("dt", null, k), h("dd", null, v)];
    clear(box).append(h("div", { class: "grid2" },
      h("div", { class: "card" }, h("div", { class: "card-body" }, h("h2", null, "Status"), h("dl", { class: "kv" },
        row("State", stateBadge(s.state)),
        row("Process ID", s.pid),
        row("Started", fmtTime(s.started_at)),
        row("Uptime", fmtDuration(s.uptime_seconds)),
        row("Memory", fmtBytes(s.memory_bytes)),
        row("Last exit code", s.last_exit_code),
        row("Last error", s.last_error),
        row("Crash restarts (10 min)", s.recent_restarts || null)))),
      h("div", { class: "card" }, h("div", { class: "card-body" }, h("h2", null, "Players"), playersBlock(s))),
      h("div", { class: "card" }, h("div", { class: "card-body" }, h("h2", null, "Server"), h("dl", { class: "kv" },
        row("ID", h("code", null, s.id)),
        row("Game", s.template_name || s.template),
        row("Template", h("code", null, s.template)),
        row("Game folder", s.install_dir ? h("code", null, s.install_dir) : null),
        row(s.install_dir ? "Added" : "Installed", s.installed ? fmtTime(s.installed_at) || "Yes" : "No"),
        row("Created", fmtTime(s.created_at)),
        row("Auto start", s.auto_start ? "On" : "Off"),
        row("Restart on crash", s.restart_on_crash ? "On" : "Off")))),
      h("div", { class: "card table-wrap" }, h("div", { class: "card-body" }, h("h2", null, "Ports"),
        (s.ports || []).length ? h("table", null, h("thead", null, h("tr", null, h("th", null, "Name"), h("th", null, "Port"), h("th", null, "Protocol"), h("th", { class: "hide-sm" }, "Use"))),
          h("tbody", null, s.ports.map((p) => h("tr", null, h("td", null, p.name), h("td", { class: "mono" }, p.port), h("td", null, p.protocol), h("td", { class: "hide-sm muted" }, p.description || ""))))) : h("p", { class: "muted" }, "None")))));
  }
  render(ctx.status);
  renderConnect(ctx.status);
  ctx.listeners.push((s) => { render(s); renderConnect(s); });
}

// ---------- hosts ----------

function hostsPage() {
  const main = shell("hosts",
    h("div", { class: "page-head" }, h("h1", null, "Hosts"), h("div", { class: "spacer" })),
    h("p", { class: "muted", style: "margin-top:-10px" }, "Each host is a machine running gsagent. The panel can manage several hosts, on this machine, your network or a private network such as Tailscale or NetBird."));
  const list = h("div", { class: "card table-wrap" }, h("div", { class: "empty" }, "Loading…"));
  main.append(list, addHostCard());

  async function load() {
    let hosts;
    try { hosts = await loadHosts(); } catch (e) { clear(list).append(h("div", { class: "card-body" }, h("div", { class: "error-box" }, e.message))); return; }
    clear(list);
    if (!hosts.length) { list.append(h("div", { class: "empty" }, "No hosts yet. Add one below.")); return; }
    list.append(h("table", null,
      h("thead", null, h("tr", null, h("th", null, "Host"), h("th", null, "Status"), h("th", { class: "hide-sm" }, "System"), h("th", { class: "hide-sm" }, "Servers"), h("th"))),
      h("tbody", null, hosts.map((a) => h("tr", null,
        h("td", { class: "name-cell" }, h("strong", null, a.name), h("div", { class: "muted mono" }, a.local ? "built in" : a.url)),
        h("td", null, h("span", { class: "badge " + (a.online ? "online" : "offline") }, a.online ? "Online" : "Offline"),
          a.error ? h("div", { class: "small", style: "color:var(--danger)" }, a.error) : null),
        h("td", { class: "hide-sm" }, a.system ? [a.system.hostname, h("div", { class: "muted small" }, `${a.system.os}/${a.system.arch} · ${a.system.cpus} CPUs · gsagent ${a.system.version}`)] : ""),
        h("td", { class: "hide-sm" }, a.system ? a.system.servers : ""),
        h("td", { class: "actions" }, a.local ? h("span", { class: "muted small" }, "This machine") : [
          h("button", { class: "small", onclick: () => edit(a) }, "Edit"),
          h("button", { class: "small danger", onclick: () => remove(a) }, "Remove")]))))));
  }

  async function remove(a) {
    if (!(await confirmBox(`Remove ${a.name}?`, "The panel forgets this host. Its game servers keep running and nothing on the host is deleted.", "Remove", true))) return;
    try { await api("DELETE", `/panel/api/agents/${enc(a.id)}`); toast(`Removed ${a.name}`); } catch (e) { toast(e.message, true); }
    load();
  }

  async function edit(a) {
    await modal((box, close) => {
      const err = h("div", { class: "error-box hidden" });
      const name = h("input", { value: a.name, required: true });
      const url = h("input", { value: a.url, required: true });
      const token = h("input", { type: "password", placeholder: "Leave empty to keep the current token", autocomplete: "off" });
      const insecure = h("input", { type: "checkbox", id: "edit-insecure", checked: a.insecure_tls });
      const ok = h("button", { class: "primary", type: "submit" }, "Save");
      append(box, h("form", {
        onsubmit: async (e) => {
          e.preventDefault();
          ok.disabled = true;
          try {
            const r = await api("PATCH", `/panel/api/agents/${enc(a.id)}`, { name: name.value, url: url.value, token: token.value, insecure_tls: insecure.checked });
            toast(r.online ? `Saved. ${r.name} is online.` : `Saved, but ${r.name} is not reachable: ${r.error}`, !r.online);
            close(true);
            load();
          } catch (ex) { err.textContent = ex.message; err.classList.remove("hidden"); ok.disabled = false; }
        },
      }, h("h2", null, "Edit host"), err,
      h("div", { class: "field" }, h("label", null, "Name"), name),
      h("div", { class: "field" }, h("label", null, "Address"), url),
      h("div", { class: "field" }, h("label", null, "API token"), token),
      h("div", { class: "check" }, insecure, h("label", { for: "edit-insecure" }, "Skip HTTPS certificate check (self-signed certificate)")),
      h("div", { class: "row" }, h("button", { type: "button", onclick: () => close(false) }, "Cancel"), ok)));
    });
  }

  function addHostCard() {
    const err = h("div", { class: "error-box hidden" });
    const name = h("input", { required: true, placeholder: "e.g. Home PC" });
    const url = h("input", { required: true, placeholder: "http://192.168.1.20:8650" });
    const token = h("input", { type: "password", required: true, placeholder: "gsa_…", autocomplete: "off" });
    const insecure = h("input", { type: "checkbox", id: "insecure" });
    const btn = h("button", { class: "primary", type: "submit" }, "Add host");
    return h("form", {
      class: "card",
      onsubmit: async (e) => {
        e.preventDefault();
        err.classList.add("hidden");
        btn.disabled = true;
        btn.textContent = "Connecting…";
        try {
          const a = await api("POST", "/panel/api/agents", { name: name.value, url: url.value, token: token.value, insecure_tls: insecure.checked });
          toast(`Added ${a.name}`);
          name.value = url.value = token.value = "";
          load();
        } catch (ex) { err.textContent = ex.message; err.classList.remove("hidden"); }
        btn.disabled = false;
        btn.textContent = "Add host";
      },
    }, h("div", { class: "card-body" },
      h("h2", null, "Add a host"),
      h("div", { class: "note", style: "margin-bottom:14px" },
        "On the other machine, run ", h("code", null, "gsagent serve --listen 0.0.0.0:8650"),
        " (or set ", h("code", null, "listen"), " in agent.json) and create a token for the panel with ",
        h("code", null, "gsagent token create panel"), ". Use a private network such as Tailscale or NetBird, or HTTPS, between the panel and the host."),
      err,
      h("div", { class: "form-grid" },
        h("div", { class: "field" }, h("label", null, "Name"), name),
        h("div", { class: "field" }, h("label", null, "Address"), url),
        h("div", { class: "field" }, h("label", null, "API token"), token)),
      h("div", { class: "check" }, insecure, h("label", { for: "insecure" }, "Skip HTTPS certificate check (self-signed certificate)")),
      btn));
  }

  load();
  every(15000, load);
}

// ---------- network ----------

const NET_MODES = [
  ["", "Local network only", "Players on your home network connect directly. To reach it from outside you would have to open ports on your router yourself."],
  ["tailscale", "Tailscale", "This machine joins your tailnet. Players and admins install Tailscale and join the same tailnet (share the machine with them). No open ports."],
  ["netbird", "NetBird", "This machine joins your NetBird network (cloud or self-hosted). Players and admins join it too. No open ports."],
  ["relay", "VPS relay", "A small relay on a cheap VPS forwards game ports to this machine through an outgoing tunnel. Players connect to the VPS and install nothing. Your home IP stays hidden."],
];

function copyButton(text) {
  return h("button", { class: "small", type: "button", title: "Copy", onclick: async (e) => {
    try { await navigator.clipboard.writeText(text); toast("Copied " + text); } catch { toast("Copy failed", true); }
    e.preventDefault();
  } }, "Copy");
}

function addressCell(a) {
  return h("span", { class: "addr" }, h("code", null, a.address), " ", copyButton(a.address),
    a.ok ? null : h("span", { class: "small", style: "color:var(--danger);margin-left:6px" }, a.error || "not available"));
}

function netBadge(ok, label) {
  return h("span", { class: "badge " + (ok ? "online" : "offline") }, label);
}

function networkPage(hostParam) {
  const head = h("div", { class: "page-head" }, h("h1", null, "Network"), h("div", { class: "spacer" }));
  const main = shell("network", head,
    h("p", { class: "muted", style: "margin-top:-10px" }, "Choose how players and admins reach a host from outside your home network, without opening ports or needing a static IP."));
  const body = h("div", null, h("div", { class: "card" }, h("div", { class: "empty" }, "Loading…")));
  main.append(body);
  let alive = true;
  onCleanup(() => { alive = false; });

  (async () => {
    let hosts;
    try { hosts = await loadHosts(); } catch (e) { clear(body).append(h("div", { class: "error-box" }, e.message)); return; }
    if (!alive) return;
    if (!hosts.length) { clear(body).append(h("div", { class: "card" }, h("div", { class: "empty" }, "No hosts yet."))); return; }
    const host = hosts.find((x) => x.id === hostParam) || hosts[0];
    if (hosts.length > 1) {
      head.append(h("label", { class: "row" }, h("span", { class: "muted" }, "Host"),
        h("select", { onchange: (e) => { location.hash = `#/network/${enc(e.target.value)}`; } },
          hosts.map((x) => h("option", { value: x.id, selected: x.id === host.id ? true : undefined }, x.name)))));
    }
    if (!host.online) { clear(body).append(h("div", { class: "error-box" }, `${host.name} is offline: ${host.error || "not reachable"}`)); return; }
    hostNetwork(body, host);
  })();

  function hostNetwork(el, host) {
    let st = null;
    let selected = null;
    const modeCards = h("div", { class: "modes" });
    const detail = h("div");
    const statusBox = h("div", { class: "net-section" });
    const addrBox = h("div", { class: "net-section" });
    const saveErr = h("div", { class: "error-box hidden" });
    const saveBtn = h("button", { class: "primary", type: "submit" }, "Save");
    const form = h("form", { class: "card", onsubmit: save }, h("div", { class: "card-body" },
      h("h2", null, "How should players and admins connect?"),
      modeCards, detail, saveErr, h("div", { class: "row" }, saveBtn)));
    clear(el).append(form, statusBox, addrBox);

    // relay fields, kept across re-renders
    const rAddr = h("input", { placeholder: "relay.example.com:7835", autocomplete: "off" });
    const rToken = h("input", { type: "password", placeholder: "gsr_…", autocomplete: "off" });
    const rFp = h("input", { placeholder: "64 hex characters, spaces allowed", autocomplete: "off", class: "mono" });
    const rPanel = h("input", { type: "number", min: "0", max: "65535", placeholder: "e.g. 8443 (empty: don't publish)" });

    function renderModes() {
      append(clear(modeCards), NET_MODES.map(([k, label, text]) => h("label", { class: "mode" + (selected === k ? " selected" : "") },
        h("input", { type: "radio", name: "netmode", value: k, checked: selected === k, onchange: () => { selected = k; renderModes(); renderDetail(); } }),
        h("div", null, h("strong", null, label, st && st.mode === k ? h("span", { class: "badge plain", style: "margin-left:8px" }, "Current") : null),
          h("div", { class: "muted small" }, text)))));
    }

    function renderDetail() {
      clear(detail);
      if (selected === "relay") {
        detail.append(h("div", { class: "note", style: "margin:4px 0 14px" },
          "On the VPS run ", h("code", null, "gsagent relay"), ". It prints the address, a token and the fingerprint to enter here. See docs/NETWORKING.md for a step-by-step guide."),
          h("div", { class: "form-grid" },
            h("div", { class: "field" }, h("label", null, "Relay address"), rAddr, h("div", { class: "help" }, "The VPS's public IP or name, port 7835 unless changed. A Tailscale or NetBird IP of the VPS also works.")),
            h("div", { class: "field" }, h("label", null, "Relay token"), rToken, h("div", { class: "help" }, st && st.relay.token_set ? "A token is saved. Leave empty to keep it." : "From gsagent relay token create NAME.")),
            h("div", { class: "field" }, h("label", null, "Certificate fingerprint"), rFp, h("div", { class: "help" }, "Pins the relay's certificate so nobody can impersonate it.")),
            h("div", { class: "field" }, h("label", null, "Publish the web panel on port"), rPanel, h("div", { class: "help" }, "Optional. Opens this panel at https://<relay>:<port>/ with the relay's certificate."))));
      } else if (selected === "tailscale" || selected === "netbird") {
        detail.append(h("div", { class: "note", style: "margin:4px 0 14px" },
          selected === "tailscale"
            ? "Saving only records your choice and shows Tailscale addresses. Tailscale itself must be installed on this host; you can connect it below."
            : "Saving only records your choice and shows NetBird addresses. NetBird itself must be installed on this host; you can connect it below."));
      }
    }

    async function save(e) {
      e.preventDefault();
      saveErr.classList.add("hidden");
      saveBtn.disabled = true;
      const body = { mode: selected };
      if (selected === "relay" || (st && st.relay.address)) {
        body.relay = { address: rAddr.value, token: rToken.value, fingerprint: rFp.value, panel_port: parseInt(rPanel.value || "0", 10) || 0 };
      }
      try {
        st = await agentApi(host.id, "PUT", "/network", body);
        rToken.value = "";
        toast("Network settings saved");
        renderModes(); renderDetail(); renderStatus();
        setTimeout(refresh, 1500);
      } catch (ex) { saveErr.textContent = ex.message; saveErr.classList.remove("hidden"); }
      saveBtn.disabled = false;
    }

    function providerCard(p, title) {
      const s = st[p];
      const key = h("input", { type: "password", autocomplete: "off", placeholder: p === "tailscale" ? "tskey-auth-…" : "Setup key" });
      const hn = h("input", { placeholder: "Optional", autocomplete: "off" });
      const ctl = h("input", { placeholder: p === "tailscale" ? "Optional, for Headscale" : "Optional, for self-hosted NetBird", autocomplete: "off" });
      const err = h("div", { class: "error-box hidden" });
      const out = h("pre", { class: "console small-console hidden" });
      const up = h("button", { class: "primary", type: "submit" }, s.connected ? "Reconnect" : "Connect");
      const row = (k, v) => (v === undefined || v === null || v === "" || (Array.isArray(v) && !v.length)) ? null : [h("dt", null, k), h("dd", null, v)];
      const install = p === "tailscale" ? "https://tailscale.com/download" : "https://docs.netbird.io/how-to/getting-started#installation";
      return h("div", { class: "card" }, h("div", { class: "card-body" },
        h("div", { class: "row", style: "margin-bottom:10px" }, h("h2", { style: "margin:0" }, title),
          s.installed ? netBadge(s.connected, s.connected ? "Connected" : (s.state || "Not connected")) : h("span", { class: "badge" }, "Not installed")),
        !s.installed ? h("p", null, `${title} is not installed on ${host.name}. `, h("a", { href: install, target: "_blank", rel: "noopener" }, `Install ${title}`), ", then come back to this page.") : [
          h("dl", { class: "kv" },
            row("Addresses", (s.ips || []).join(", ")),
            row("Name", s.dns_name),
            row("Network", s.network),
            row("Peers", s.peers),
            row("Version", s.version),
            row("Error", s.error)),
          s.login_url && !s.connected ? h("div", { class: "warn-box", style: "margin-top:12px" }, "Finish signing in: ",
            h("a", { href: s.login_url, target: "_blank", rel: "noopener" }, s.login_url)) : null,
          h("form", {
            style: "margin-top:16px",
            onsubmit: async (e) => {
              e.preventDefault();
              err.classList.add("hidden");
              up.disabled = true;
              up.textContent = "Connecting…";
              try {
                const r = await agentApi(host.id, "POST", `/network/${p}/up`, { auth_key: key.value, hostname: hn.value, control_url: ctl.value });
                key.value = "";
                if (r.login_url) toast("Open the sign-in link to finish connecting");
                else toast(r.done ? `${title} connected` : `${title} is still connecting`);
                if (r.output) { out.textContent = r.output; out.classList.remove("hidden"); }
              } catch (ex) { err.textContent = ex.message; err.classList.remove("hidden"); }
              up.disabled = false;
              up.textContent = s.connected ? "Reconnect" : "Connect";
              refresh();
            },
          },
          h("div", { class: "form-grid" },
            h("div", { class: "field" }, h("label", null, p === "tailscale" ? "Auth key" : "Setup key"), key,
              h("div", { class: "help" }, "Optional. Without a key you get a sign-in link to open in your browser.")),
            h("div", { class: "field" }, h("label", null, "Machine name"), hn),
            h("div", { class: "field" }, h("label", null, p === "tailscale" ? "Login server" : "Management URL"), ctl)),
          err, out,
          h("div", { class: "row" }, up,
            s.connected ? h("button", { type: "button", class: "danger", onclick: async () => {
              if (!(await confirmBox(`Disconnect ${title}?`, `${host.name} leaves the ${title} network. Players and admins who connect over ${title} lose access, and if you are using the panel over ${title} you will be cut off.`, "Disconnect", true))) return;
              try { await agentApi(host.id, "POST", `/network/${p}/down`); toast(`${title} disconnected`); } catch (ex) { toast(ex.message, true); }
              refresh();
            } }, "Disconnect") : null))]));
    }

    function relayCard() {
      const r = st.relay;
      const label = { connected: "Connected", connecting: "Connecting", error: "Not connected", stopped: "Off" }[r.state] || r.state;
      const fw = r.forwards || [];
      return h("div", { class: "card" }, h("div", { class: "card-body" },
        h("div", { class: "row", style: "margin-bottom:10px" }, h("h2", { style: "margin:0" }, "VPS relay"), netBadge(r.state === "connected", label)),
        r.error ? h("div", { class: "error-box" }, r.error) : null,
        h("dl", { class: "kv" },
          r.address ? [h("dt", null, "Relay"), h("dd", { class: "mono" }, r.address)] : null,
          r.public_host ? [h("dt", null, "Players connect to"), h("dd", { class: "mono" }, r.public_host)] : null,
          r.connected_since ? [h("dt", null, "Connected since"), h("dd", null, fmtTime(r.connected_since))] : null),
        fw.length ? h("div", { class: "table-wrap", style: "margin-top:12px" }, h("table", null,
          h("thead", null, h("tr", null, h("th", null, "Forward"), h("th", null, "Port"), h("th", null, "Status"))),
          h("tbody", null, fw.map((f) => h("tr", null,
            h("td", null, f.server_name ? `${f.server_name} · ${f.port_name}` : f.port_name),
            h("td", { class: "mono" }, `${f.port}/${f.proto}`),
            h("td", null, f.ok ? netBadge(true, "Open") : f.pending ? h("span", { class: "badge" }, "Waiting") : [netBadge(false, "Failed"), h("div", { class: "small", style: "color:var(--danger)" }, f.error)])))))) : null));
    }

    function renderStatus() {
      clear(statusBox);
      if (st.mode === "relay" || st.relay.address) statusBox.append(relayCard());
      if (st.mode === "tailscale" || (st.mode !== "netbird" && st.tailscale.installed)) statusBox.append(providerCard("tailscale", "Tailscale"));
      if (st.mode === "netbird" || (st.mode !== "tailscale" && st.netbird.installed)) statusBox.append(providerCard("netbird", "NetBird"));
      clear(addrBox);
      const how = { tailscale: "Players join your tailnet, then connect to:", netbird: "Players join your NetBird network, then connect to:", relay: "Players connect to the relay. They need nothing else installed." }[st.mode];
      if (!how) return;
      addrBox.append(h("div", { class: "card" }, h("div", { class: "card-body" },
        h("h2", null, "Addresses"),
        st.panel_url ? h("p", null, "Web panel: ", h("a", { href: st.panel_url, target: "_blank", rel: "noopener" }, st.panel_url)) : null,
        h("p", { class: "muted" }, how),
        st.addresses.length ? h("div", { class: "table-wrap" }, h("table", null,
          h("thead", null, h("tr", null, h("th", null, "Server"), h("th", null, "Address"), h("th", { class: "hide-sm" }, "Protocol"))),
          h("tbody", null, st.addresses.map((a) => h("tr", null,
            h("td", null, h("a", { href: `#/server/${enc(host.id)}/${enc(a.server_id)}` }, a.server_name), h("div", { class: "muted small" }, a.port_name)),
            h("td", null, addressCell(a)),
            h("td", { class: "hide-sm" }, a.protocol))))))
          : h("p", { class: "muted" }, st.host ? "No servers yet." : "Addresses appear once the connection is up."))));
    }

    async function refresh() {
      if (!alive) return;
      try {
        const fresh = await agentApi(host.id, "GET", "/network");
        if (!alive) return;
        const first = st === null;
        st = fresh;
        if (first) {
          selected = st.mode;
          rAddr.value = st.relay.address || "";
          rFp.value = st.relay.fingerprint ? st.relay.fingerprint.replace(/(.{4})(?!$)/g, "$1 ") : "";
          rPanel.value = st.relay.panel_port || "";
          renderModes(); renderDetail();
        }
        // Don't redraw while the admin is typing in a status card form.
        if (!statusBox.contains(document.activeElement)) renderStatus();
      } catch (e) {
        if (e.status === 404 || e.status === 501) {
          clear(el).append(h("div", { class: "error-box" }, `${host.name} runs an older gsagent without networking. Update it to v0.3.0 or newer.`));
          alive = false;
        } else if (e.status !== 401) toast(e.message, true);
      }
    }
    refresh();
    every(5000, refresh);
  }
}

// ---------- users and account ----------

function usersPage() {
  const main = shell("users", h("div", { class: "page-head" }, h("h1", null, "Users")),
    h("p", { class: "muted", style: "margin-top:-10px" }, "Everyone listed here is an admin with full access to the panel and all hosts."));
  const list = h("div", { class: "card table-wrap" }, h("div", { class: "empty" }, "Loading…"));
  const err = h("div", { class: "error-box hidden" });
  const user = h("input", { required: true, autocomplete: "off" });
  const pass = h("input", { type: "password", required: true, minlength: "8", autocomplete: "new-password" });
  const btn = h("button", { class: "primary", type: "submit" }, "Add user");
  main.append(list, h("form", {
    class: "card",
    onsubmit: async (e) => {
      e.preventDefault();
      err.classList.add("hidden");
      btn.disabled = true;
      try {
        await api("POST", "/panel/api/users", { username: user.value, password: pass.value });
        toast(`Added ${user.value}`);
        user.value = pass.value = "";
        load();
      } catch (ex) { err.textContent = ex.message; err.classList.remove("hidden"); }
      btn.disabled = false;
    },
  }, h("div", { class: "card-body" }, h("h2", null, "Add a user"), err,
    h("div", { class: "form-grid" },
      h("div", { class: "field" }, h("label", null, "Username"), user),
      h("div", { class: "field" }, h("label", null, "Password"), pass, h("div", { class: "help" }, "At least 8 characters. They can change it under their account."))),
    btn)));

  async function load() {
    let users;
    try { users = await api("GET", "/panel/api/users"); } catch (e) { clear(list).append(h("div", { class: "card-body" }, h("div", { class: "error-box" }, e.message))); return; }
    clear(list).append(h("table", null,
      h("thead", null, h("tr", null, h("th", null, "Username"), h("th", null, "Created"), h("th"))),
      h("tbody", null, users.map((u) => h("tr", null,
        h("td", null, h("strong", null, u.username), u.username.toLowerCase() === state.user.toLowerCase() ? h("span", { class: "muted" }, " (you)") : null),
        h("td", null, fmtTime(u.created_at)),
        h("td", { class: "actions" }, users.length > 1 ? h("button", { class: "small danger", onclick: () => remove(u.username) }, "Remove") : null))))));
  }
  async function remove(name) {
    const self = name.toLowerCase() === state.user.toLowerCase();
    if (!(await confirmBox(`Remove ${name}?`, self ? "You are removing your own account and will be signed out." : `${name} can no longer sign in.`, "Remove", true))) return;
    try { await api("DELETE", `/panel/api/users/${enc(name)}`); toast(`Removed ${name}`); } catch (e) { toast(e.message, true); }
    if (self) { state.user = null; route(); return; }
    load();
  }
  load();
}

function accountPage() {
  const main = shell("", h("div", { class: "page-head" }, h("h1", null, "Your account")));
  const err = h("div", { class: "error-box hidden" });
  const cur = h("input", { type: "password", required: true, autocomplete: "current-password" });
  const nw = h("input", { type: "password", required: true, minlength: "8", autocomplete: "new-password" });
  const nw2 = h("input", { type: "password", required: true, autocomplete: "new-password" });
  const btn = h("button", { class: "primary", type: "submit" }, "Change password");
  main.append(h("form", {
    class: "card", style: "max-width:460px",
    onsubmit: async (e) => {
      e.preventDefault();
      err.classList.add("hidden");
      if (nw.value !== nw2.value) { err.textContent = "The new passwords don't match."; err.classList.remove("hidden"); return; }
      btn.disabled = true;
      try {
        await api("POST", "/panel/api/account/password", { current: cur.value, new: nw.value });
        toast("Password changed. Other sign-ins were signed out.");
        cur.value = nw.value = nw2.value = "";
      } catch (ex) { err.textContent = ex.message; err.classList.remove("hidden"); }
      btn.disabled = false;
    },
  }, h("div", { class: "card-body" },
    h("p", null, "Signed in as ", h("strong", null, state.user), "."),
    h("h2", null, "Change password"), err,
    h("div", { class: "field" }, h("label", null, "Current password"), cur),
    h("div", { class: "field" }, h("label", null, "New password"), nw),
    h("div", { class: "field" }, h("label", null, "Repeat new password"), nw2),
    btn)));
}

start();

"use strict";
// termiplus management UI. Talks to ./api/ (same origin). Every state change
// asks the user first and sends the X-Termiplus-UI header the server requires.

const $ = (id) => document.getElementById(id);

// status shows a short result message. kind: "error" for a failure, "ok" for a
// finished action, anything else for a plain progress note. The element is a
// polite live region (role=status), so a screen reader announces each message.
function status(text, isError, ok) {
  const el = $("status");
  el.textContent = text || "";
  el.className = isError ? "error" : ok ? "ok" : "";
}
function done(text) { status(text, false, true); }

// One date format everywhere: "2026-12-02 21:47" in the viewer's local time.
function fmtDate(value) {
  const d = new Date(value);
  if (!value || isNaN(d)) return "not recorded";
  const p = (n) => String(n).padStart(2, "0");
  return d.getFullYear() + "-" + p(d.getMonth() + 1) + "-" + p(d.getDate()) + " " + p(d.getHours()) + ":" + p(d.getMinutes());
}

async function api(path, options) {
  const opts = Object.assign({ credentials: "same-origin", headers: {} }, options || {});
  if (opts.method && opts.method !== "GET") {
    opts.headers["X-Termiplus-UI"] = "1";
    opts.headers["Content-Type"] = "application/json";
  }
  const resp = await fetch("api/" + path, opts);
  const text = await resp.text();
  let body = null;
  try { body = text ? JSON.parse(text) : null; } catch (e) { body = null; }
  if (!resp.ok) {
    throw new Error((body && body.error) || resp.status + " " + resp.statusText);
  }
  return body;
}

function el(tag, attrs, children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (k === "text") node.textContent = v;
    else node.setAttribute(k, v);
  }
  for (const c of children || []) node.append(c);
  return node;
}

function safeURL(u) {
  try {
    const parsed = new URL(u, location.href);
    return parsed.protocol === "https:" || parsed.protocol === "http:" ? parsed.href : null;
  } catch (e) {
    return null;
  }
}

// Native modal dialogs contain keyboard focus, close on Escape and restore focus.
let activeDialog = null;
function ask(title, content, accept = "Continue", read = () => true, danger = false) {
  if (activeDialog) return Promise.resolve(null);
  return new Promise((resolve) => {
    const previous = document.activeElement;
    const scrollY = window.scrollY;
    const previousTop = document.body.style.top;
    document.body.style.top = -scrollY + "px";
    document.documentElement.classList.add("dialog-open");
    const dialog = el("dialog", { "aria-labelledby": "dialog-title" });
    activeDialog = dialog;
    const form = el("form", {});
    const error = el("p", { class: "error", role: "alert" });
    const cancel = el("button", { type: "button", text: "Cancel", autofocus: "autofocus" });
    const submit = el("button", { class: danger ? "danger solid" : "primary", type: "submit", text: accept });
    form.append(el("h2", { id: "dialog-title", text: title }), ...content, error,
      el("div", { class: "dialog-actions" }, [cancel, submit]));
    dialog.append(form);
    let value = null;
    cancel.addEventListener("click", () => dialog.close());
    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      submit.disabled = true;
      try {
        value = await read();
        dialog.close();
      } catch (e) { error.textContent = e.message; }
      finally { submit.disabled = false; }
    });
    dialog.addEventListener("close", () => {
      activeDialog = null;
      dialog.remove();
      document.documentElement.classList.remove("dialog-open");
      document.body.style.top = previousTop;
      window.scrollTo(0, scrollY);
      if (previous && previous.isConnected) previous.focus();
      resolve(value);
    }, { once: true });
    document.body.append(dialog);
    dialog.showModal();
  });
}
// confirmAction asks before a change. opts.title names the action, opts.accept
// labels the confirm button and opts.danger styles it red for actions that
// overwrite or destroy data.
function confirmAction(message, opts) {
  const o = opts || {};
  return ask(o.title || "Confirm action", [el("p", { text: message })], o.accept || "Continue", () => true, o.danger === true);
}

async function startWorkspace(ws, button) {
  const title = ws.label || ws.name;
  const what = ws.persistent ? "a persistent session (your home is kept)" : "a temporary session";
  if (!await confirmAction("Start " + what + " of \"" + title + "\"?", { title: "Start workspace?", accept: "Start" })) return;
  button.disabled = true;
  status("Starting " + title + " …");
  try {
    await api("sessions", { method: "POST", body: JSON.stringify({ workspace: ws.name, persistent: ws.persistent }) });
    done("Started " + title + ".");
    await loadSessions();
  } catch (e) {
    status(e.message, true);
  } finally {
    button.disabled = false;
  }
}

// Workspace labels by workspace name, filled by loadWorkspaces. The console shows
// these names, never the container name (session_id).
const workspaceLabels = new Map();
const workspaceConnections = new Map();

function sessionName(s) {
  return s.label || workspaceLabels.get(s.workspace) || s.workspace || "Session";
}

async function removeSession(s, button) {
  const keep = s.persistent ? " Your home folder is kept." : "";
  if (!await confirmAction("Remove " + sessionName(s) + "?" + keep, { title: "Remove session?", accept: "Remove", danger: true })) return;
  button.disabled = true;
  try {
    await api("sessions/" + encodeURIComponent(s.session_id), { method: "DELETE" });
    done("Removed " + sessionName(s) + ".");
    await loadSessions();
  } catch (e) {
    status(e.message, true);
    button.disabled = false;
  }
}

async function loadWorkspaces() {
  const list = await api("workspaces");
  for (const ws of list) {
    workspaceLabels.set(ws.name, ws.label || ws.name);
    workspaceConnections.set(ws.name, ws.connection_name || ws.label || ws.name);
  }
  loadBackups(list).catch((e) => status(e.message, true));
  const ul = $("workspaces");
  ul.replaceChildren();
  for (const ws of list) {
    const title = ws.label || ws.name;
    const button = el("button", { class: "primary", type: "button", text: "Start", "aria-label": "Start " + title });
    button.addEventListener("click", () => startWorkspace(ws, button));
    const purpose = ws.desktop ? "A Linux desktop for graphical apps." : ws.connection_name === "Terminal with Docker"
      ? "A Linux shell that keeps your home folder and can also run Docker containers."
      : ws.persistent
      ? "A Linux shell that keeps your home folder between sessions."
      : "A fresh Linux shell with nothing from your home folder. Deleted after " + (ws.idle_seconds ? Math.ceil(ws.idle_seconds / 60) + " minutes" : "the configured idle period") + " without use; useful for trying things or letting an AI run commands without touching your files.";
    const text = [el("span", { class: "name", text: title })];
    text.push(el("span", { class: "help", text: ws.description || purpose }));
    text.push(el("span", { class: "meta", text: "Open WebUI connection: " + (ws.connection_name || ws.label || ws.name) }));
    ul.append(el("li", { class: "workspace" }, [el("div", { class: "ws-text" }, text), button]));
  }
  $("workspaces-section").hidden = false;
}

async function loadSessions() {
  const list = await api("sessions");
  const ul = $("sessions");
  ul.replaceChildren();
  if (list.length === 0) ul.append(el("li", { class: "meta", text: "No sessions." }));
  for (const s of list) {
    const remove = el("button", { class: "danger", type: "button", text: "Remove" });
    remove.addEventListener("click", () => removeSession(s, remove));
    const reset = el("button", { type: "button", text: "Reset" });
    reset.addEventListener("click", () => resetSession(s, reset));
    const actions = [
      el("div", { class: "action-row" }, [reset, remove]),
      el("span", { class: "help", text: "Use the " + (workspaceConnections.get(s.workspace) || sessionName(s)) + " connection in Open WebUI. Desktop, browser, files and app previews are available there." }),
    ];
    if (s.persistent && homeRemoveEnabled) {
      // Wiping is kept apart from Reset and Remove, which both keep the files.
      const wipe = el("button", { class: "danger", type: "button", text: "Wipe home" });
      wipe.addEventListener("click", () => wipeHome(s, wipe));
      actions.push(el("div", { class: "danger-zone" }, [
        el("span", { text: "Wipe home erases all files in your home folder. A backup is made first. Reset and Remove keep your files." }),
        el("div", { class: "action-row" }, [wipe]),
      ]));
    }
    const meta = [s.persistent ? "persistent home" : "temporary", s.running ? "running" : "stopped"];
    if (s.running && s.started_at) meta.push("started " + fmtDate(s.started_at));
    const heading = el("div", { class: "session-heading" }, [
      el("span", { class: "name", text: sessionName(s) }),
      el("span", { class: "meta", text: meta.join(" · ") }),
    ]);
    const card = el("li", { class: "session-card", "data-session": s.session_id }, [
      heading, s.desktop === true ? desktopPreview(s) : terminalPreview(s),
      el("div", { class: "session-actions" }, actions),
    ]);
    ul.append(card);
  }
  refreshPreviews();
  $("sessions-section").hidden = false;
}

function terminalPreview(session) {
  const box = el("div", { class: "terminal-preview" });
  box.append(el("strong", { text: session.running ? "Terminal running" : "Stopped" }));
  box.append(el("span", { text: "Running since: " + (session.running ? fmtDate(session.started_at) : "—") }));
  box.append(el("span", { text: "Last activity observed by gateway: " + fmtDate(session.last_activity) }));
  if (!session.persistent && session.running) {
    const remaining = session.idle_expires_at ? Math.max(0, Math.ceil((new Date(session.idle_expires_at) - Date.now()) / 60000)) : null;
    box.append(el("span", { text: remaining === null ? (session.last_activity ? "Idle deletion paused while connected" : "Idle deletion time unavailable") : remaining > 0 ? "Idle deletion in about " + remaining + " min" : "Idle deletion pending" }));
  }
  return box;
}

// A desktop that has just started has not painted its taskbar yet, and a
// screenshot taken then (or an earlier cached one) shows a mostly black screen.
// Until the desktop is this old the box says "Starting…" and no image is
// requested; until it is PREVIEW_SETTLE_MS old the image is re-fetched every
// refresh instead of being cached for 30 seconds.
const PREVIEW_READY_MS = 25000;
const PREVIEW_SETTLE_MS = 120000;

// Images are fetched only for running desktops while this tab is visible.
// A failed/stopped preview loses its src so an old screen is never shown offline.
// Every state uses the same box size as a preview image.
function desktopPreview(session) {
  const box = el("div", { class: "desktop-preview" });
  const started = session.started_at ? Date.parse(session.started_at) : NaN;
  const label = el("span", { text: session.running ? (ageOf(started) < PREVIEW_READY_MS ? "Starting…" : "Loading preview…") : "Stopped: no preview" });
  box.append(label);
  if (session.running) {
    const image = el("img", { alt: "Current desktop screen", hidden: "hidden", "data-preview": encodeURIComponent(session.session_id), "data-started": String(started) });
    image.addEventListener("load", () => { image.hidden = false; label.hidden = true; box.classList.add("has-preview"); });
    image.addEventListener("error", () => {
      image.hidden = true;
      box.classList.remove("has-preview");
      const failedSrc = image.getAttribute("src");
      image.removeAttribute("src");
      const stamp = String(image.dataset.stamp || "");
      label.textContent = "Loading preview…";
      label.hidden = false;
      // An image error carries no status, so ask again: 503 with
      // X-Preview-State "starting" is a desktop that has not painted yet. It
      // is retried on the next refresh and shown as "Starting…".
      fetch(failedSrc || "", { credentials: "same-origin" }).then((r) => r.status === 503 && r.headers.get("X-Preview-State") === "starting", () => false).then((starting) => {
        if (image.getAttribute("src")) return;
        if (starting) { label.textContent = "Starting…"; return; }
        image.dataset.failed = stamp;
        label.textContent = "Preview unavailable";
      });
    });
    box.append(image);
  }
  return box;
}

// ageOf is the age in ms of a desktop started at the given time, or Infinity when the start time is unknown.
function ageOf(started) {
  return Number.isFinite(started) ? Math.max(0, Date.now() - started) : Infinity;
}

function refreshPreviews() {
  if (document.visibilityState !== "visible") return;
  for (const image of document.querySelectorAll("img[data-preview]")) {
    const age = ageOf(Number(image.dataset.started));
    const label = image.parentNode.querySelector("span");
    if (age < PREVIEW_READY_MS) {
      image.hidden = true;
      image.parentNode.classList.remove("has-preview");
      image.removeAttribute("src");
      label.textContent = "Starting…";
      label.hidden = false;
      continue;
    }
    const stamp = age < PREVIEW_SETTLE_MS ? Date.now() : Math.floor(Date.now() / 30000);
    const url = "api/desktops/" + image.dataset.preview + "/preview?t=" + stamp;
    if (image.dataset.failed === String(stamp)) continue;
    image.dataset.stamp = String(stamp);
    if (image.getAttribute("src") !== url) image.src = url;
  }
}
// A young desktop is re-fetched every few seconds; an old one follows the 30 s bucket.
setInterval(refreshPreviews, 5000);
let refreshingSessions = false;
async function refreshVisibleSessions() {
  if (document.visibilityState !== "visible" || refreshingSessions || $("sessions-section").hidden) return;
  refreshingSessions = true;
  try {
    const sessions = await api("sessions");
    const current = new Map(sessions.map((s) => [s.session_id, s]));
    for (const card of $("sessions").children) {
      const session = current.get(card.dataset.session) || { running: false };
      const terminal = card.querySelector(".terminal-preview");
      if (terminal) { terminal.replaceWith(terminalPreview(session)); continue; }
      const box = card.querySelector(".desktop-preview");
      if (!box) continue;
      const running = Boolean(box.querySelector("img[data-preview]"));
      if (running !== Boolean(session.running)) box.replaceWith(desktopPreview(session));
    }
    refreshPreviews();
  } catch (e) { status(e.message, true); }
  finally { refreshingSessions = false; }
}
setInterval(refreshVisibleSessions, 30000);
document.addEventListener("visibilitychange", refreshVisibleSessions);

async function resetSession(s, button) {
  const what = s.persistent
    ? "Start " + sessionName(s) + " again from a fresh container? Your files in the home folder are kept. Programs you installed elsewhere are lost."
    : "Remove this " + sessionName(s) + "? Its files are deleted. The next use starts a fresh one.";
  if (!await confirmAction(what, { title: "Reset session?", accept: "Reset", danger: !s.persistent })) return;
  button.disabled = true;
  status("Resetting " + sessionName(s) + " …");
  try {
    await api("sessions/" + encodeURIComponent(s.session_id) + "/reset", { method: "POST" });
    done("Reset " + sessionName(s) + ".");
    await loadSessions();
  } catch (e) {
    status(e.message, true);
  } finally {
    button.disabled = false;
  }
}

let homeRemoveEnabled = false;

async function wipeHome(s, button) {
  const what = "Wipe the home of " + sessionName(s) + "? All files in your home folder are erased and the workspace starts again with an empty home. A backup is made first. If the backup fails, nothing is erased.";
  if (!await confirmAction(what, { title: "Wipe home?", accept: "Wipe home", danger: true })) return;
  button.disabled = true;
  status("Wiping the home of " + sessionName(s) + " …");
  try {
    await api("sessions/" + encodeURIComponent(s.session_id) + "/wipe-home", { method: "POST" });
    done("Wiped the home of " + sessionName(s) + ". A backup was made first.");
    await loadSessions();
  } catch (e) {
    status(e.message, true);
  } finally {
    button.disabled = false;
  }
}

// --- backups (copies of the home folder) -------------------------------------

function sizeText(n) {
  if (n >= 1 << 30) return (n / (1 << 30)).toFixed(1) + " GiB";
  if (n >= 1 << 20) return (n / (1 << 20)).toFixed(1) + " MiB";
  return Math.max(1, Math.round(n / 1024)) + " KiB";
}

async function loadBackups(workspaces) {
  const box = $("backups");
  box.replaceChildren();
  const seen = new Set();
  let any = false;
  for (const ws of workspaces.filter((w) => w.persistent)) {
    let res;
    try {
      res = await api("snapshots/" + encodeURIComponent(ws.name));
    } catch (e) {
      continue; // no home yet, or backups not configured
    }
    if (seen.has(res.home)) continue;
    seen.add(res.home);
    any = true;
    const title = ws.label || ws.name;
    const take = el("button", { class: "primary", type: "button", text: "Back up now" });
    take.addEventListener("click", async () => {
      take.disabled = true;
      status("Backing up the home of " + title + " …");
      try {
        await api("snapshots/" + encodeURIComponent(ws.name), { method: "POST" });
        await loadBackups(workspaces);
        done("Backup created.");
      } catch (e) {
        status(e.message, true);
        take.disabled = false;
      }
    });
    const head = [el("span", { class: "name", text: "Home of " + title }), take];
    const now = res.current_home_download_url && safeURL(res.current_home_download_url);
    if (now) head.splice(1, 0, el("a", { class: "button", href: now, text: "Download home" }));
    head.push(el("span", { class: "meta", text: "Keeps the newest " + res.keep + " backups" }));
    const ul = el("ul", { class: "backup-list" });
    for (const sn of res.snapshots) {
      const when = fmtDate(sn.created);
      const restore = el("button", { type: "button", text: "Restore" });
      restore.addEventListener("click", async () => {
        if (!await confirmAction("Restore the backup of " + when + "? The workspace stops. Files from the backup replace newer versions. Files created after the backup stay.", { title: "Restore backup?", accept: "Restore backup", danger: true })) return;
        restore.disabled = true;
        status("Restoring …");
        try {
          await api("snapshots/" + encodeURIComponent(ws.name) + "/" + encodeURIComponent(sn.id) + "/restore", { method: "POST" });
          await loadSessions();
          done("Restored " + title + " from the backup of " + when + ". The workspace starts again on its next use.");
        } catch (e) {
          status(e.message, true);
        } finally {
          restore.disabled = false;
        }
      });
      const del = el("button", { class: "danger", type: "button", text: "Delete" });
      del.addEventListener("click", async () => {
        if (!await confirmAction("Delete the backup of " + when + "? This cannot be undone.", { title: "Delete backup?", accept: "Delete backup", danger: true })) return;
        del.disabled = true;
        try {
          await api("snapshots/" + encodeURIComponent(ws.name) + "/" + encodeURIComponent(sn.id), { method: "DELETE" });
          await loadBackups(workspaces);
          done("Backup deleted.");
        } catch (e) {
          status(e.message, true);
          del.disabled = false;
        }
      });
      const items = [el("span", { class: "name", text: when }), restore, del];
      const dl = sn.download_url && safeURL(sn.download_url);
      if (dl) items.splice(1, 0, el("a", { class: "button", href: dl, text: "Download" }));
      items.push(el("span", { class: "meta", text: sizeText(sn.size) }));
      ul.append(el("li", {}, items));
    }
    if (res.snapshots.length === 0) ul.append(el("li", { class: "meta", text: "No backups yet." }));
    box.append(el("div", { class: "home" }, [el("div", { class: "home-head" }, head), ul]));
  }
  $("backups-section").hidden = !any;
}

async function loadAdmin() {
  const ent = await api("admin/entitlements");
  $("entitlements").value = JSON.stringify(ent.entitlements, null, 2);
  $("entitlements").readOnly = !ent.editable;
  $("save-entitlements").disabled = !ent.editable;
  try {
    setNetpolicy(await api("admin/netpolicy"));
  } catch (e) {
    setNetpolicy({});
    $("np-error").textContent = e.message;
    netpolicyLocked(true);
  }
  await loadAudit();
  $("admin-section").hidden = false;
}

async function loadAudit() {
  const body = $("audit").tBodies[0];
  body.replaceChildren();
  let entries;
  try {
    entries = (await api("admin/audit")).entries;
  } catch (e) {
    body.append(el("tr", {}, [el("td", { colspan: "4", text: e.message })]));
    return;
  }
  if (!entries.length) body.append(el("tr", {}, [el("td", { colspan: "4", text: "Nothing recorded yet." })]));
  for (const e of entries) {
    const args = e.args ? " " + JSON.stringify(e.args) : "";
    const result = e.outcome + (e.error ? ": " + e.error : "");
    body.append(el("tr", {}, [
      el("td", { text: e.time.replace("T", " ").replace(/\.\d+Z$|Z$/, "") }),
      el("td", { text: e.actor }),
      el("td", { class: "mono", text: e.tool + args }),
      el("td", { class: e.outcome === "ok" ? "" : "bad", text: result }),
    ]));
  }
}

function saver(button, field, path, what) {
  $(button).addEventListener("click", async () => {
    let body;
    try {
      body = JSON.parse($(field).value);
    } catch (e) {
      status(what + ": not valid JSON (" + e.message + ")", true);
      return;
    }
    if (!await confirmAction("Replace the " + what + " for everyone?", { title: "Save " + what + "?", accept: "Save" })) return;
    $(button).disabled = true;
    try {
      await api(path, { method: "PUT", body: JSON.stringify(body) });
      done("Saved the " + what + ".");
      await Promise.all([loadAdmin(), loadWorkspaces().catch(() => {})]);
    } catch (e) {
      status(what + ": " + e.message, true);
    } finally {
      $(button).disabled = false;
    }
  });
}

// Network policy editor: one row per DNS entry and per internal access rule.
// The checks mirror internal/netpolicy for convenience only; the server stays
// the authority and its error is shown as is.
const NP_PROTOS = ["tcp", "udp"];

function npField(label, control, msg) {
  return el("label", { class: "np-field" }, [el("span", { text: label }), control, msg]);
}

function npInput(label, value, extra) {
  const msg = el("span", { class: "np-msg", role: "alert" });
  const input = el("input", Object.assign({ type: "text", value: value, spellcheck: "false", autocomplete: "off" }, extra || {}));
  return { field: npField(label, input, msg), input, msg };
}

function npRemove(row, what) {
  const b = el("button", { type: "button", class: "danger", text: "Remove", "aria-label": "Remove " + what });
  b.addEventListener("click", () => { row.remove(); npSync(); });
  return b;
}

function npSync() {
  $("np-dns-empty").hidden = $("np-dns").children.length > 0;
  $("np-egress-empty").hidden = $("np-egress").children.length > 0;
}

function addDNSRow(entry) {
  const name = npInput("Name", entry.name || "", { placeholder: "files.internal" });
  const ip = npInput("IP address", entry.ip || "", { placeholder: "10.0.0.5" });
  const row = el("div", { class: "np-row", "data-kind": "dns" }, [name.field, ip.field]);
  row.append(npRemove(row, "DNS entry"));
  row.np = { name, ip };
  $("np-dns").append(row);
  npSync();
  return row;
}

function addEgressRow(rule) {
  const cidr = npInput("Network (CIDR)", rule.cidr || "", { placeholder: "10.0.0.0/24 or 10.0.0.5/32" });
  const port = npInput("Port (0 = all)", String(rule.port == null ? 0 : rule.port), { inputmode: "numeric" });
  const sel = el("select", {}, NP_PROTOS.map((p) => el("option", { value: p, text: p.toUpperCase() })));
  sel.value = NP_PROTOS.includes(rule.proto) ? rule.proto : "tcp";
  const pmsg = el("span", { class: "np-msg", role: "alert" });
  const row = el("div", { class: "np-row", "data-kind": "egress" }, [cidr.field, port.field, npField("Protocol", sel, pmsg)]);
  row.append(npRemove(row, "access rule"));
  row.np = { cidr, port, sel };
  $("np-egress").append(row);
  npSync();
  return row;
}

function setNetpolicy(p) {
  $("np-dns").replaceChildren();
  $("np-egress").replaceChildren();
  $("np-error").textContent = "";
  for (const e of (p && p.dns_entries) || []) addDNSRow(e);
  for (const r of (p && p.egress_allow) || []) addEgressRow(r);
  npSync();
  netpolicyLocked(false);
}

function netpolicyLocked(locked) {
  for (const n of $("netpolicy").querySelectorAll("input, select, button")) n.disabled = locked;
  $("save-netpolicy").disabled = locked;
}

function npMark(f, text) {
  f.input.setAttribute("aria-invalid", text ? "true" : "false");
  f.msg.textContent = text;
  return !text;
}

function npValidIPv4(s) {
  const m = /^(\d{1,3})\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$/.exec(s);
  return !!m && m.slice(1).every((x) => Number(x) <= 255);
}

function npValidIP(s) {
  return npValidIPv4(s) || (s.includes(":") && /^[0-9a-fA-F:.]+$/.test(s));
}

function npValidName(s) {
  if (!s || s.length > 253) return false;
  return s.split(".").every((l) => l.length > 0 && l.length <= 63 && /^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$/.test(l));
}

// collectNetpolicy validates every row, marks the bad fields and returns the
// policy to send, or null when something is wrong.
function collectNetpolicy() {
  let ok = true;
  const names = new Set();
  const dns = [];
  for (const row of $("np-dns").children) {
    const name = row.np.name.input.value.trim();
    const ip = row.np.ip.input.value.trim();
    let nameErr = "";
    if (!name) nameErr = "Enter a host name.";
    else if (!npValidName(name)) nameErr = "Use letters, digits, hyphens and dots only.";
    else if (names.has(name.toLowerCase())) nameErr = "This name is listed twice.";
    names.add(name.toLowerCase());
    const ipErr = !ip ? "Enter an IP address." : npValidIP(ip) ? "" : "Not a valid IP address.";
    ok = npMark(row.np.name, nameErr) && ok;
    ok = npMark(row.np.ip, ipErr) && ok;
    dns.push({ name, ip });
  }
  const egress = [];
  for (const row of $("np-egress").children) {
    const cidr = row.np.cidr.input.value.trim();
    const portText = row.np.port.input.value.trim();
    let cidrErr = "";
    const m = /^([0-9.]+)\/(\d{1,2})$/.exec(cidr);
    if (!cidr) cidrErr = "Enter a network such as 10.0.0.0/24, or a host such as 10.0.0.5/32.";
    else if (!m || !npValidIPv4(m[1]) || Number(m[2]) > 32) cidrErr = "Use IPv4 with a prefix length, for example 10.0.0.0/24.";
    const port = Number(portText);
    const portErr = /^\d{1,5}$/.test(portText) && port <= 65535 ? "" : "Enter a port from 0 to 65535 (0 means every port).";
    ok = npMark(row.np.cidr, cidrErr) && ok;
    ok = npMark(row.np.port, portErr) && ok;
    egress.push({ cidr, port, proto: row.np.sel.value });
  }
  return ok ? { dns_entries: dns, egress_allow: egress } : null;
}

function initNetpolicy() {
  $("np-dns-add").addEventListener("click", () => addDNSRow({}).np.name.input.focus());
  $("np-egress-add").addEventListener("click", () => addEgressRow({}).np.cidr.input.focus());
  $("save-netpolicy").addEventListener("click", async () => {
    $("np-error").textContent = "";
    const body = collectNetpolicy();
    if (!body) {
      $("np-error").textContent = "Fix the marked fields before saving.";
      return;
    }
    if (!await confirmAction("Replace the network policy for everyone?", { title: "Save network policy?", accept: "Save" })) return;
    const button = $("save-netpolicy");
    button.disabled = true;
    try {
      await api("admin/netpolicy", { method: "PUT", body: JSON.stringify(body) });
      done("Saved the network policy.");
      await Promise.all([loadAdmin(), loadWorkspaces().catch(() => {})]);
    } catch (e) {
      $("np-error").textContent = e.message;
      status("network policy: " + e.message, true);
      button.disabled = false;
    }
  });
}

async function main() {
  saver("save-entitlements", "entitlements", "admin/entitlements", "workspace entitlements");
  initNetpolicy();
  try {
    const me = await api("me");
    homeRemoveEnabled = me.home_remove === true;
    $("roles").textContent = me.roles.includes("termiplus-admin") ? "Administrator" : "";
    if (me.roles.includes("termiplus-admin")) await loadAdmin().catch((e) => status(e.message, true));
    if (!me.linked) {
      status("Your sign-in is not linked to an Open WebUI user yet. Use the termiplus tool in Open WebUI once, then reload.", true);
      return;
    }
    // Workspaces first: session cards use their labels.
    await loadWorkspaces().catch((e) => status(e.message, true));
    await loadSessions();
  } catch (e) {
    status(e.message, true);
  }
}

main();

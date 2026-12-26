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
  let resp, text;
  try {
    resp = await fetch("api/" + path, opts);
    text = await resp.text();
  } catch (e) {
    // The outcome of a change is unknown without the answer.
    if (opts.method === "POST") throw new Error("The connection was lost. The server may have finished the action. Reload this page and check before you try again.");
    throw e;
  }
  let body = null;
  try { body = text ? JSON.parse(text) : null; } catch (e) { body = null; }
  if (!resp.ok) {
    const err = new Error((body && body.error) || resp.status + " " + resp.statusText);
    err.status = resp.status;
    throw err;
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

// Workspace labels by workspace name, filled by loadWorkspaces. The console shows
// these names, never the container name (session_id).
const workspaceLabels = new Map();
const workspaceConnections = new Map();

function sessionName(s) {
  return s.label || workspaceLabels.get(s.workspace) || s.workspace || "Session";
}

async function removeSession(s, button) {
  const what = s.persistent
    ? "The workspace and programs installed outside the home folder are deleted. Your home folder and backups stay. It starts again when you use it next."
    : "All its files are deleted.";
  // Someone who removes a session does not want one to be started for them.
  autoStartAllowed = false;
  autoStartCancelled = true;
  if (!await confirmAction("Remove " + sessionName(s) + "? " + what, { title: "Remove session?", accept: "Remove", danger: true })) return;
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

let workspaceList = [];

async function loadWorkspaces() {
  const list = await api("workspaces");
  workspaceList = list;
  for (const ws of list) {
    workspaceLabels.set(ws.name, ws.label || ws.name);
    workspaceConnections.set(ws.name, ws.connection_name || ws.label || ws.name);
  }
  loadBackups(list).catch((e) => status(e.message, true));
}

async function loadSessions() {
  const list = await api("sessions");
  const ul = $("sessions");
  ul.replaceChildren();
  if (list.length === 0) ul.append(el("li", { class: "meta", text: "No sessions. A workspace starts when you use it in Open WebUI." }));
  for (const s of list) {
    const remove = el("button", { class: "danger", type: "button", text: "Remove" });
    remove.addEventListener("click", () => removeSession(s, remove));
    const reset = el("button", { type: "button", text: "Reset" });
    reset.addEventListener("click", () => resetSession(s, reset));
    const description = (workspaceList.find((w) => w.name === s.workspace) || {}).description;
    const actions = [
      el("div", { class: "action-row" }, [reset, remove]),
      ...(description ? [el("span", { class: "help workspace-description", text: description })] : []),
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
    if (s.persistent && s.desktop === true) actions.push(desktopSizeControl(s));
    const card = el("li", { class: "session-card", "data-session": s.session_id }, [
      heading, s.desktop === true ? desktopPreview(s) : terminalPreview(s),
      el("div", { class: "session-actions" }, actions),
    ]);
    ul.append(card);
  }
  refreshPreviews();
  $("sessions-section").hidden = false;
  autoStart();
}

// --- desktop size --------------------------------------------------------------
// The size changes only here, on a click, with a restart of the workspace: the
// model's pixel coordinates then always match the screen.
const DESKTOP_SIZES = ["1280x800", "1920x1080", "2560x1440"];

// desktopSizeControl stays hidden when the server offers no choice.
function desktopSizeControl(s) {
  const box = el("div", { class: "desktop-size", role: "group", "aria-label": "Desktop size of " + sessionName(s), hidden: "hidden" });
  const path = "desktop-size/" + encodeURIComponent(s.workspace);
  api(path).then((info) => {
    const id = "desktop-size-" + s.session_id;
    const select = el("select", { id: id });
    const option = (size, note) => el("option", { value: size, text: size.replace("x", " × ") + (note ? " (" + note + ")" : "") });
    for (const size of new Set([...DESKTOP_SIZES, info.default, info.size])) {
      select.append(option(size, size === info.default ? "default" : ""));
    }
    select.value = info.size;
    const apply = el("button", { type: "button", text: "Apply" });
    const note = el("span", { class: "help", role: "status" });
    // A stored choice that equals the current default can be cleared: applying
    // it changes nothing but follows the default from now on.
    const redundant = info.chosen !== "" && info.chosen === info.default;
    const sync = () => { apply.disabled = select.value === info.size && !(redundant && select.value === info.default); };
    select.addEventListener("change", () => { note.textContent = ""; sync(); });
    if (redundant) note.textContent = "Your choice is the same as the default. Press Apply to follow the default from now on.";
    apply.addEventListener("click", () => setDesktopSize(s, path, select.value, info.size, apply));
    sync();
    box.append(el("label", { for: id, text: "Desktop size" }), el("div", { class: "action-row" }, [select, apply]), note);
    box.hidden = false;
  }).catch(() => {});
  return box;
}

async function setDesktopSize(s, path, size, current, button) {
  const restarts = " restarts: open programs close, and programs installed outside the home folder are lost. Files in your home folder stay.";
  // The current size again only clears a stored choice. Another tab may have
  // changed the size since, so this asks too.
  const what = size === current
    ? "Use the default desktop size for " + sessionName(s) + " from now on? If the size was changed in another window, the workspace" + restarts
    : "Change the desktop size of " + sessionName(s) + " to " + size.replace("x", " × ") + "? The workspace" + restarts + " Larger sizes need a faster connection.";
  if (!await confirmAction(what, { title: "Change desktop size?", accept: "Apply" })) return;
  button.disabled = true;
  status("Changing the desktop size of " + sessionName(s) + " …");
  try {
    const res = await api(path, { method: "POST", body: JSON.stringify({ size: size }) });
    done("Desktop size set to " + res.size.replace("x", " × ") + (res.restarted ? ". The workspace restarted." : "."));
    await loadSessions();
  } catch (e) {
    // The size may be saved although the restart failed: show what is stored.
    await loadSessions().catch(() => {});
    status(e.message, true);
  }
}

// autoStart starts the first persistent workspace once per page load, when the
// user has no running persistent session. It waits until the page is visible.
let autoStartAllowed = true;
// Set by Remove; also stops a start that still waits for its sessions lookup.
let autoStartCancelled = false;
async function autoStart() {
  if (!autoStartAllowed) return;
  if (document.visibilityState !== "visible") {
    document.addEventListener("visibilitychange", autoStart, { once: true });
    return;
  }
  autoStartAllowed = false;
  const ws = workspaceList.find((w) => w.persistent);
  if (!ws) return;
  const title = ws.label || ws.name;
  try {
    // The list may be old when the page was in the background.
    const sessions = await api("sessions");
    if (sessions.some((s) => s.persistent && s.running)) return;
    if (autoStartCancelled) return;
    status("Starting " + title + " …");
    await api("sessions", { method: "POST", body: JSON.stringify({ workspace: ws.name, persistent: true }) });
    done("Started " + title + ".");
    await loadSessions();
  } catch (e) {
    // 403: this user may not start it. The empty list says what to do.
    if (e.status === 403) status("");
    else status(e.message, true);
  }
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
  // A wipe makes a backup first and never replaces one. If the list cannot be
  // read, the server still refuses at the limit.
  const backups = await api("snapshots/" + encodeURIComponent(s.workspace)).catch(() => null);
  if (backups && backups.snapshots.length >= backups.keep) {
    status("Cannot wipe the home of " + sessionName(s) + ": the backup limit is reached (" + backups.snapshots.length + " of " + backups.keep + "). Delete a backup first, then try again.", true);
    return;
  }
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
    // Also a failed wipe may have made its backup.
    await loadBackups(workspaceList).catch(() => {});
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
    take.addEventListener("click", () => backUp(ws, title, take, workspaces));
    const head = [el("span", { class: "name", text: "Home of " + title }), take];
    const now = res.current_home_download_url && safeURL(res.current_home_download_url);
    if (now) head.splice(1, 0, el("a", { class: "button", href: now, text: "Download home" }));
    head.push(el("span", { class: "meta", text: res.snapshots.length + " of " + res.keep + " backups" }));
    const ul = el("ul", { class: "backup-list" });
    for (const sn of res.snapshots) {
      const when = fmtDate(sn.created);
      const restore = el("button", { type: "button", text: "Restore" });
      restore.addEventListener("click", async () => {
        if (!await confirmAction("Restore the backup of " + when + "? A running workspace stops and starts again. Files from the backup replace newer versions. Files created after the backup stay.", { title: "Restore backup?", accept: "Restore backup", danger: true })) return;
        restore.disabled = true;
        status("Restoring …");
        try {
          const res = await api("snapshots/" + encodeURIComponent(ws.name) + "/" + encodeURIComponent(sn.id) + "/restore", { method: "POST" });
          await afterRestore(ws, "Restored " + title + " from the backup of " + when + ".", res && res.restarted);
          await loadSessions();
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

// Workspaces with a backup in progress: a second click does nothing.
const backingUp = new Set();

// backUp makes a backup. At the limit it asks first and names what is deleted.
async function backUp(ws, title, button, workspaces) {
  if (backingUp.has(ws.name)) return;
  backingUp.add(ws.name);
  const path = "snapshots/" + encodeURIComponent(ws.name);
  // The button stays enabled until the question is answered: a disabled button
  // cannot get the focus back when the dialog closes.
  try {
    // Ask the server again: the page may be old, and the dialog names a date.
    const res = await api(path);
    const excess = res.snapshots.length - res.keep + 1;
    const replace = excess > 0 && res.keep > 0;
    let query = "";
    if (replace) {
      // The yes covers only this backup and older ones.
      query = "?prune=" + encodeURIComponent(res.snapshots[res.keep - 1].id);
      // The list is newest first.
      const oldest = fmtDate(res.snapshots[res.snapshots.length - 1].created);
      const gone = excess === 1 ? "the oldest backup, from " + oldest + ", is deleted" : "the " + excess + " oldest backups are deleted, the oldest from " + oldest;
      if (!await confirmAction("The backup limit is reached. If you make a new backup, " + gone + ". This cannot be undone.", { title: "Replace oldest backup?", accept: "Replace oldest", danger: true })) return;
    }
    button.disabled = true;
    status("Backing up the home of " + title + " …");
    await api(path + query, { method: "POST" });
    await loadBackups(workspaces);
    done("Backup created.");
  } catch (e) {
    if (e.status === 409) {
      await loadBackups(workspaces);
      status("No backup was made. The list is now up to date. If the backup limit is reached, press Back up now again to replace the oldest, or delete a backup. (" + e.message + ")", true);
    } else status(e.message, true);
  } finally {
    backingUp.delete(ws.name);
    button.disabled = false;
  }
}

// afterRestore says what happened to the workspace. restarted is absent when
// none was running: then start it the normal way, which checks the role.
async function afterRestore(ws, restored, restarted) {
  if (restarted === true) return done(restored + " What ran before runs again.");
  if (restarted === false) return status(restored + " A workspace could not start again. Use it in Open WebUI or reload this page.", true);
  status(restored + " Starting the workspace …");
  try {
    await api("sessions", { method: "POST", body: JSON.stringify({ workspace: ws.name, persistent: true }) });
    done(restored + " The workspace is started.");
  } catch (e) {
    if (e.status === 403) done(restored);
    else status(restored + " The workspace could not start: " + e.message, true);
  }
}

// --- workspace entitlements ---------------------------------------------------
// The JSON text is what gets saved. The form reads and writes the same object.
let entState = { default: "allow", workspaces: {} };
let entEditable = false;
// Workspaces shown in the form: name to label, from the admin's own list plus
// every name seen in the entitlements (label null). The admin's list leaves out
// what the admin may not use.
const entNames = new Map();
// Group names typed but not yet added, by workspace: a redraw keeps them.
const entDrafts = new Map();

const isObject = (v) => v !== null && typeof v === "object" && !Array.isArray(v);
const hasOwn = (o, k) => Object.prototype.hasOwnProperty.call(o, k);

function entWrite() {
  $("entitlements").value = JSON.stringify(entState, null, 2);
  $("ent-error").textContent = "";
}

function entRow(name) {
  const label = entNames.get(name);
  const title = label && label !== name ? label + " (" + name + ")" : name;
  const listed = hasOwn(entState.workspaces, name);
  const select = el("select", { "aria-label": "Access to " + title }, [
    el("option", { value: "default", text: "Default: " + (entState.default === "deny" ? "nobody" : "everyone who signs in") }),
    el("option", { value: "groups", text: "Only these groups" }),
  ]);
  select.value = listed ? "groups" : "default";
  select.disabled = !entEditable;
  const li = el("li", { "data-workspace": name }, [
    el("span", { class: "name", text: title }),
    el("span", { class: "np-field" }, [select]),
  ]);
  const redraw = (focus) => {
    const next = entRow(name);
    li.replaceWith(next);
    const target = next.querySelector(focus);
    if (target) target.focus();
  };
  select.addEventListener("change", () => {
    if (select.value === "groups") entState.workspaces[name] = [];
    else { delete entState.workspaces[name]; entDrafts.delete(name); }
    entWrite();
    redraw("select");
  });
  if (label === null) li.append(el("span", { class: "meta", text: "Not in your workspace list: you have no access to it, or it no longer exists. The server does not save a name that no longer exists; choose Default to remove it." }));
  if (!listed) return li;
  const groups = entState.workspaces[name];
  const chips = el("div", { class: "action-row" });
  groups.forEach((group, i) => {
    const remove = el("button", { type: "button", text: group + " ×", "aria-label": "Remove group " + group + " from " + title });
    remove.disabled = !entEditable;
    remove.addEventListener("click", () => { groups.splice(i, 1); entWrite(); redraw("input"); });
    chips.append(remove);
  });
  if (!groups.length) chips.append(el("span", { class: "np-warn", text: "Add at least one group, or choose Default." }));
  const input = el("input", { type: "text", spellcheck: "false", autocomplete: "off", placeholder: "Group name", "aria-label": "Group name for " + title });
  const add = el("button", { type: "button", text: "Add group" });
  input.disabled = add.disabled = !entEditable;
  input.value = entDrafts.get(name) || "";
  input.addEventListener("input", () => entDrafts.set(name, input.value));
  const commit = () => {
    const group = input.value.trim();
    if (!group) return;
    if (!groups.includes(group)) groups.push(group);
    entDrafts.delete(name);
    entWrite();
    redraw("input");
  };
  add.addEventListener("click", commit);
  input.addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); commit(); } });
  li.append(el("div", { class: "ent-groups" }, [chips, el("div", { class: "action-row" }, [input, add])]));
  return li;
}

function entRender() {
  for (const name of Object.keys(entState.workspaces)) {
    if (!entNames.has(name)) entNames.set(name, null);
  }
  $("ent-default").value = entState.default;
  $("ent-default").disabled = $("ent-new").disabled = $("ent-add").disabled = !entEditable;
  $("ent-rows").replaceChildren(...Array.from(entNames.keys(), entRow));
}

// entParse returns the object in the JSON text, or throws when the form cannot
// show it. The server does the real validation.
function entParse() {
  const value = JSON.parse($("entitlements").value);
  if (!isObject(value)) throw new Error("expected an object");
  if (value.workspaces == null) value.workspaces = {};
  if (!isObject(value.workspaces) || !Object.values(value.workspaces).every((g) => Array.isArray(g) && g.every((x) => typeof x === "string"))) {
    throw new Error('"workspaces" must map each name to a list of group names');
  }
  return value;
}

async function loadEntitlements() {
  const ent = await api("admin/entitlements");
  // An admin without a linked account has no workspace list; the stored names
  // and "Add workspace" still work.
  const list = await api("workspaces").catch(() => null);
  entNames.clear();
  entDrafts.clear();
  for (const ws of list || []) entNames.set(ws.name, ws.label || ws.name);
  entEditable = ent.editable !== false;
  entState = ent.entitlements;
  if (!entState.workspaces) entState.workspaces = {};
  $("entitlements").readOnly = !entEditable;
  $("save-entitlements").disabled = !entEditable;
  $("ent-note").textContent = !entEditable ? "Read only: this server has no entitlements file." : list ? "" : "Your workspace list is not available. Only stored names are shown.";
  $("ent-note").hidden = !$("ent-note").textContent;
  entWrite();
  entRender();
}

function initEntitlements() {
  $("ent-default").addEventListener("change", () => {
    entState.default = $("ent-default").value;
    entWrite();
    entRender();
  });
  const addName = () => {
    const name = $("ent-new").value.trim();
    if (!name) return;
    if (!entNames.has(name)) entNames.set(name, name);
    if (!hasOwn(entState.workspaces, name)) entState.workspaces[name] = [];
    $("ent-new").value = "";
    entWrite();
    entRender();
    Array.from($("ent-rows").children).find((r) => r.dataset.workspace === name).querySelector("input").focus();
  };
  $("ent-add").addEventListener("click", addName);
  $("ent-new").addEventListener("keydown", (e) => { if (e.key === "Enter") { e.preventDefault(); addName(); } });
  $("entitlements").addEventListener("input", () => {
    try {
      entState = entParse();
    } catch (e) {
      $("ent-error").textContent = "The form does not show this text yet: " + e.message;
      return;
    }
    $("ent-error").textContent = "";
    entRender();
  });
  $("save-entitlements").addEventListener("click", saveEntitlements);
}

async function saveEntitlements() {
  const what = "workspace entitlements";
  // A group name that was typed but not added would be lost without notice.
  if (Array.from($("ent-rows").querySelectorAll("input")).some((i) => i.value.trim())) {
    $("ent-error").textContent = "Press Add group for the name you typed, or clear the field.";
    return;
  }
  let body;
  try {
    body = JSON.parse($("entitlements").value);
  } catch (e) {
    status(what + ": not valid JSON (" + e.message + ")", true);
    return;
  }
  if (!await confirmAction("Replace the " + what + " for everyone?", { title: "Save " + what + "?", accept: "Save" })) return;
  const button = $("save-entitlements");
  button.disabled = true;
  try {
    await api("admin/entitlements", { method: "PUT", body: JSON.stringify(body) });
    done("Saved the " + what + ".");
    // The network policy is not reloaded: it may have unsaved changes.
    await Promise.all([loadEntitlements(), loadAudit(), loadWorkspaces().catch(() => {})]);
  } catch (e) {
    status(what + ": " + e.message, true);
  } finally {
    button.disabled = !entEditable;
  }
}

async function loadNetpolicy() {
  try {
    setNetpolicy(await api("admin/netpolicy"));
  } catch (e) {
    setNetpolicy({});
    $("np-error").textContent = e.message;
    netpolicyLocked(true);
  }
}

async function loadAdmin() {
  await loadEntitlements();
  await loadNetpolicy();
  await loadDeparted();
  await loadAudit();
  $("admin-section").hidden = false;
}

// loadDeparted lists returned users whose homes are not all restored. The
// section stays hidden when there are none or the cleanup is not configured.
async function loadDeparted() {
  let open = [];
  try {
    open = (await api("admin/departed")).departed.filter((e) => e.returned_at);
  } catch (e) {
    if (e.status !== 400) status("departed users: " + e.message, true);
  }
  $("departed-section").hidden = !open.length;
  $("departed").replaceChildren(...open.map((e) => {
    const name = e.username || e.subject;
    const retry = el("button", { type: "button", text: "Restore again" });
    const resolve = el("button", { type: "button", text: "Mark as resolved" });
    const buttons = [retry, resolve];
    retry.addEventListener("click", () => departedAction("restore", name, buttons));
    resolve.addEventListener("click", async () => {
      if (!await confirmAction("Mark the record of " + name + " as resolved? termiplus stops trying to restore these homes. The archived backups stay on the server. Check first that " + name + " has all files.",
        { title: "Mark as resolved?", accept: "Mark as resolved", danger: true })) return;
      await departedAction("resolve", name, buttons);
    });
    return el("li", {}, [
      el("strong", { text: name }),
      el("p", { class: "np-warn", text: e.error || "The restore has not finished." }),
      el("div", { class: "action-row" }, buttons),
    ]);
  }));
}

async function departedAction(action, name, buttons) {
  for (const b of buttons) b.disabled = true;
  status(action === "resolve" ? "Closing the record of " + name + " …" : "Restoring the homes of " + name + " …");
  try {
    await api("admin/departed", { method: "POST", body: JSON.stringify({ action: action, username: name }) });
    done(action === "resolve" ? "Marked the record of " + name + " as resolved." : "Restored the homes of " + name + ".");
  } catch (e) {
    status(e.message, true);
  }
  await Promise.all([loadDeparted(), loadAudit()]);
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

// npSaved is the policy the server has; npSavedForm is the form as it showed it.
let npSaved = {};
let npSavedForm = "";

function npForm() {
  const values = (id) => Array.from($(id).children, (row) => Array.from(row.querySelectorAll("input, select"), (n) => n.value.trim()));
  return JSON.stringify([values("np-dns"), values("np-egress")]);
}

// ipv4Number returns an IPv4 address as a number, or null.
function ipv4Number(s) {
  return npValidIPv4(s) ? s.split(".").reduce((n, part) => n * 256 + Number(part), 0) : null;
}

// npCIDR splits an IPv4 network such as 10.0.0.0/24, or returns null.
function npCIDR(s) {
  const m = /^([0-9.]+)\/(\d{1,2})$/.exec(s);
  return m && npValidIPv4(m[1]) && Number(m[2]) <= 32 ? { base: m[1], bits: Number(m[2]) } : null;
}

function cidrContains(cidr, ip) {
  const net = npCIDR(cidr), a = ipv4Number(ip);
  if (!net || a === null) return false;
  const size = 2 ** (32 - net.bits);
  return Math.floor(a / size) === Math.floor(ipv4Number(net.base) / size);
}

// Only private addresses are blocked and can be opened by a rule.
function isPrivate(ip) {
  return ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"].some((net) => cidrContains(net, ip));
}

function npDNSNote(row, rules) {
  const ip = row.np.ip.input.value.trim();
  const note = row.np.note;
  if (!isPrivate(ip) || rules.some((r) => cidrContains(r, ip))) {
    note.replaceChildren();
    return;
  }
  // Keep the button when nothing changed, so that it keeps the focus.
  if (note.dataset.ip === ip && note.children.length) return;
  note.dataset.ip = ip;
  const allow = el("button", { type: "button", text: "Allow access", "aria-label": "Allow access to " + ip });
  allow.addEventListener("click", () => {
    const added = addEgressRow({ cidr: ip + "/32", port: "" });
    npSync();
    added.np.port.input.focus();
  });
  note.replaceChildren(el("span", { class: "np-warn", text: "No access rule covers " + ip + " yet." }), allow);
}

function npRuleNote(row, saved) {
  const cidr = row.np.cidr.input.value.trim();
  const portText = row.np.port.input.value.trim();
  const net = npCIDR(cidr);
  const port = Number(portText);
  if (!net || !/^\d{1,5}$/.test(portText) || port > 65535) {
    row.np.note.replaceChildren();
    return;
  }
  const proto = row.np.sel.value;
  const target = net.bits === 32 ? net.base : "the network " + cidr;
  const where = port === 0 ? "every " + proto.toUpperCase() + " port" : proto.toUpperCase() + " port " + port;
  const isSaved = saved.some((r) => r.cidr === cidr && r.port === port && r.proto === proto);
  const lines = [el("p", { text: (isSaved ? "Workspaces may reach " : "After saving, workspaces may reach ") + target + " on " + where + "." })];
  if (port === 0) lines.push(el("p", { class: "np-warn", text: "Warning: this opens every port." }));
  if (net.bits < 24) lines.push(el("p", { class: "np-warn", text: "Warning: this network is larger than /24." }));
  row.np.note.replaceChildren(...lines);
}

function npSync() {
  $("np-dns-empty").hidden = $("np-dns").children.length > 0;
  $("np-egress-empty").hidden = $("np-egress").children.length > 0;
  const rows = Array.from($("np-egress").children);
  const rules = rows.map((row) => row.np.cidr.input.value.trim());
  for (const row of $("np-dns").children) npDNSNote(row, rules);
  for (const row of rows) npRuleNote(row, npSaved.egress_allow || []);
  const dirty = npForm() !== npSavedForm;
  $("np-dirty").textContent = dirty ? "Unsaved changes" : "";
  $("np-discard").disabled = !dirty;
}

// The add*Row callers run npSync once, after all their rows are there.
function addDNSRow(entry) {
  const name = npInput("Name", entry.name || "", { placeholder: "files.internal" });
  const ip = npInput("IP address", entry.ip || "", { placeholder: "10.0.0.5" });
  const row = el("div", { class: "np-row", "data-kind": "dns" }, [name.field, ip.field]);
  const note = el("div", { class: "np-note" });
  row.append(npRemove(row, "DNS entry"), note);
  row.np = { name, ip, note };
  $("np-dns").append(row);
  return row;
}

function addEgressRow(rule) {
  const cidr = npInput("Network (CIDR)", rule.cidr || "", { placeholder: "10.0.0.0/24 or 10.0.0.5/32" });
  const port = npInput("Port (0 = all)", String(rule.port == null ? 0 : rule.port), { inputmode: "numeric" });
  const sel = el("select", {}, NP_PROTOS.map((p) => el("option", { value: p, text: p.toUpperCase() })));
  sel.value = NP_PROTOS.includes(rule.proto) ? rule.proto : "tcp";
  const pmsg = el("span", { class: "np-msg", role: "alert" });
  const row = el("div", { class: "np-row", "data-kind": "egress" }, [cidr.field, port.field, npField("Protocol", sel, pmsg)]);
  const note = el("div", { class: "np-note" });
  row.append(npRemove(row, "access rule"), note);
  row.np = { cidr, port, sel, note };
  $("np-egress").append(row);
  return row;
}

function setNetpolicy(p) {
  $("np-dns").replaceChildren();
  $("np-egress").replaceChildren();
  $("np-error").textContent = "";
  npSaved = p || {};
  for (const e of npSaved.dns_entries || []) addDNSRow(e);
  for (const r of npSaved.egress_allow || []) addEgressRow(r);
  npSavedForm = npForm();
  npSync();
  netpolicyLocked(false);
}

function netpolicyLocked(locked) {
  for (const n of $("netpolicy").querySelectorAll("input, select, button")) n.disabled = locked;
  $("save-netpolicy").disabled = locked;
  if (locked) $("np-discard").disabled = true;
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
  $("np-dns-add").addEventListener("click", () => { const row = addDNSRow({}); npSync(); row.np.name.input.focus(); });
  $("np-egress-add").addEventListener("click", () => { const row = addEgressRow({}); npSync(); row.np.cidr.input.focus(); });
  $("netpolicy").addEventListener("input", npSync);
  $("netpolicy").addEventListener("change", npSync);
  $("np-discard").addEventListener("click", () => setNetpolicy(npSaved));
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
      // The reload enables the button again, or leaves it locked when it fails.
      await Promise.all([loadNetpolicy(), loadAudit()]);
    } catch (e) {
      $("np-error").textContent = e.message;
      status("network policy: " + e.message, true);
      button.disabled = false;
    }
  });
}

async function main() {
  initEntitlements();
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

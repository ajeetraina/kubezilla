// KubeZilla dashboard. Plain JS, no build step: the file is embedded in the kz binary.
"use strict";

const state = {
  tab: "overview",
  ns: "",
  config: null,
  pods: [],
  timer: null,
  openPod: null,
};

const $ = (id) => document.getElementById(id);

function esc(v) {
  return String(v ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
}

function age(ts) {
  if (!ts) return "";
  const s = Math.max(0, (Date.now() - new Date(ts).getTime()) / 1000);
  if (s < 120) return `${Math.floor(s)}s`;
  if (s < 7200) return `${Math.floor(s / 60)}m`;
  if (s < 172800) return `${Math.floor(s / 3600)}h`;
  return `${Math.floor(s / 86400)}d`;
}

function badge(text, kind) {
  return `<span class="badge b-${esc(kind)}">${esc(text)}</span>`;
}

function qs() {
  return state.ns ? `?namespace=${encodeURIComponent(state.ns)}` : "";
}

async function api(path, opts = {}) {
  const init = { ...opts, headers: { ...(opts.headers || {}) } };
  if (init.method === "POST") init.headers["X-KubeZilla"] = "1";
  const res = await fetch(path, init);
  const type = res.headers.get("Content-Type") || "";
  const body = type.includes("application/json") ? await res.json() : await res.text();
  if (!res.ok) throw new Error((body && body.error) || body || res.statusText);
  return body;
}

function errorBox(err) {
  return `<div class="error">${esc(err.message || err)}</div>`;
}

function table(headers, rows, rowAttrs = () => "") {
  if (!rows.length) return "";
  return `<table><thead><tr>${headers.map((h) => `<th>${esc(h)}</th>`).join("")}</tr></thead>
    <tbody>${rows.map((r, i) => `<tr ${rowAttrs(i)}>${r.map((c) => `<td>${c}</td>`).join("")}</tr>`).join("")}</tbody></table>`;
}

function isolationBadge(iso, privileged) {
  const kind = iso === "runc" ? "warn" : iso === "unknown" ? "done" : "ok";
  return badge(iso, kind) + (privileged ? " " + badge("privileged", "bad") : "");
}

// ---------- Overview ----------
async function renderOverview() {
  const el = $("overview");
  try {
    const ov = await api(`/api/overview${qs()}`);
    const h = ov.pods.byHealth || {};
    const f = ov.findings || {};
    const a = ov.agents;
    const agentSub = !a.installed
      ? `Agent Sandbox not installed`
      : `${a.ready} ready · ${a.privileged} privileged · ${a.unisolated} without kernel isolation`;
    el.innerHTML = `
      ${(ov.errors || []).map((e) => errorBox(e)).join("")}
      <div class="cards">
        <div class="card"><div class="label">Nodes</div><div class="value">${ov.nodes.ready}/${ov.nodes.total}</div><div class="sub">ready</div></div>
        <div class="card ${h.bad ? "alert" : ""}"><div class="label">Pods</div><div class="value">${ov.pods.total}</div>
          <div class="sub">${h.ok || 0} healthy · ${h.warn || 0} pending/not ready · ${h.bad || 0} failing · ${h.done || 0} completed</div></div>
        <div class="card ${a.privileged || a.unisolated ? "alert" : ""}"><div class="label">AI agents (sandboxes)</div><div class="value">${a.total}</div><div class="sub">${esc(agentSub)}</div></div>
        <div class="card ${f.critical ? "alert" : ""}"><div class="label">Findings</div><div class="value">${(f.critical || 0) + (f.warning || 0) + (f.info || 0)}</div>
          <div class="sub">${f.critical || 0} critical · ${f.warning || 0} warning · ${f.info || 0} info</div></div>
      </div>
      <h3>Needs attention</h3>
      <div id="attention"></div>`;
    const pods = await api(`/api/pods${qs()}`);
    const bad = pods.filter((p) => p.health === "bad" || p.health === "warn");
    $("attention").innerHTML = bad.length
      ? podTable(bad)
      : `<div class="empty">No failing or pending pods in scope.</div>`;
    wirePodRows($("attention"), bad);
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

// ---------- Pods ----------
function podTable(pods) {
  return table(
    ["Namespace", "Name", "Status", "Ready", "Restarts", "Isolation", "Node", "Age"],
    pods.map((p) => [
      esc(p.namespace),
      `${esc(p.name)}${p.sandbox ? ` ${badge("agent", "info")}` : ""}`,
      badge(p.status, p.health),
      esc(p.ready),
      p.restarts > 0 ? `<span class="warnline">${p.restarts}</span>` : "0",
      isolationBadge(p.isolation, p.privileged),
      `<span class="muted">${esc(p.node)}</span>`,
      age(p.created),
    ]),
    (i) => `class="clickable" data-i="${i}"`,
  ) || `<div class="empty">No pods in scope.</div>`;
}

function wirePodRows(container, pods) {
  container.querySelectorAll("tr[data-i]").forEach((tr) => {
    tr.addEventListener("click", () => openPod(pods[Number(tr.dataset.i)]));
  });
}

async function renderPods() {
  try {
    state.pods = await api(`/api/pods${qs()}`);
    drawPods();
  } catch (e) {
    $("podTable").innerHTML = errorBox(e);
  }
}

function drawPods() {
  const q = $("podFilter").value.trim().toLowerCase();
  const onlyProblems = $("podProblems").checked;
  const onlyAgents = $("podAgents").checked;
  const pods = state.pods.filter((p) => {
    if (onlyProblems && !(p.health === "bad" || p.health === "warn")) return false;
    if (onlyAgents && !p.sandbox) return false;
    if (!q) return true;
    return [p.namespace, p.name, p.status, p.node].some((v) => (v || "").toLowerCase().includes(q));
  });
  $("podTable").innerHTML = podTable(pods);
  wirePodRows($("podTable"), pods);
}

// ---------- Pod drawer ----------
function openPod(p) {
  state.openPod = p;
  $("drawerTitle").textContent = `${p.namespace}/${p.name}`;
  const canAct = state.config && state.config.enableActions;
  $("drawerBody").innerHTML = `
    <dl class="kv">
      <dt>Status</dt><dd>${badge(p.status, p.health)}</dd>
      <dt>Ready</dt><dd>${esc(p.ready)} · ${p.restarts} restarts</dd>
      <dt>Node</dt><dd>${esc(p.node || "—")}</dd>
      <dt>Isolation</dt><dd>${isolationBadge(p.isolation, p.privileged)}</dd>
      ${p.sandbox ? `<dt>Agent Sandbox</dt><dd>${esc(p.sandbox)}</dd>` : ""}
      <dt>Age</dt><dd>${age(p.created)}</dd>
    </dl>
    <div class="toolbar">
      <label>Container <select id="logContainer">${(p.containers || []).map((c) => `<option>${esc(c)}</option>`).join("")}</select></label>
      <label class="toggle"><input type="checkbox" id="logPrevious"> Previous</label>
      <button id="logReload" type="button">Reload logs</button>
      <button id="podDelete" type="button" class="danger" ${canAct ? "" : "disabled"}
        title="${canAct ? "Delete this pod (its controller will recreate it)" : "Start with kz dashboard --enable-actions to allow this"}">Delete pod</button>
    </div>
    <pre class="logs" id="logs">loading…</pre>`;
  $("drawer").hidden = false;
  $("logReload").addEventListener("click", loadLogs);
  $("logContainer").addEventListener("change", loadLogs);
  $("logPrevious").addEventListener("change", loadLogs);
  $("podDelete").addEventListener("click", deletePod);
  loadLogs();
}

async function loadLogs() {
  const p = state.openPod;
  if (!p) return;
  const c = $("logContainer").value;
  const prev = $("logPrevious").checked;
  $("logs").textContent = "loading…";
  try {
    const text = await api(`/api/pods/${encodeURIComponent(p.namespace)}/${encodeURIComponent(p.name)}/logs?tail=500&container=${encodeURIComponent(c)}${prev ? "&previous=true" : ""}`);
    $("logs").textContent = text || "(no output)";
    $("logs").scrollTop = $("logs").scrollHeight;
  } catch (e) {
    $("logs").textContent = `Could not load logs: ${e.message}`;
  }
}

async function deletePod() {
  const p = state.openPod;
  const btn = $("podDelete");
  if (btn.dataset.armed !== "1") {
    // Two-step confirm instead of a modal dialog.
    btn.dataset.armed = "1";
    btn.textContent = "Click again to confirm";
    setTimeout(() => { btn.dataset.armed = ""; btn.textContent = "Delete pod"; }, 4000);
    return;
  }
  btn.disabled = true;
  try {
    await api(`/api/pods/${encodeURIComponent(p.namespace)}/${encodeURIComponent(p.name)}/delete`, { method: "POST" });
    btn.textContent = "Deleted";
    refresh();
  } catch (e) {
    btn.textContent = "Failed";
    $("logs").textContent = `Delete failed: ${e.message}`;
  }
}

function closeDrawer() {
  $("drawer").hidden = true;
  state.openPod = null;
}

// ---------- Agents ----------
async function renderAgents() {
  const el = $("agents");
  try {
    const v = await api(`/api/agents${qs()}`);
    if (!v.api.installed) {
      el.innerHTML = `<div class="empty">
        <p><strong>Agent Sandbox isn't installed on this cluster.</strong></p>
        <p>Install the controller to run AI agents in gVisor, Kata or microVM isolation, then they'll show up here.</p>
        <p><a href="https://agent-sandbox.sigs.k8s.io/" target="_blank" rel="noopener noreferrer">agent-sandbox.sigs.k8s.io</a></p></div>`;
      return;
    }
    const sbRows = v.sandboxes.map((s) => [
      esc(s.namespace),
      `${esc(s.name)}${(s.warnings || []).map((w) => `<div class="warnline">⚠ ${esc(w)}</div>`).join("")}`,
      badge(s.ready === "True" ? "Ready" : (s.reason || s.ready), s.ready === "True" ? "ok" : s.ready === "False" ? "bad" : "warn"),
      isolationBadge(s.isolation, s.privileged),
      s.pod ? badge(s.pod.status, s.pod.health) + ` <span class="muted">${esc(s.pod.ready)}</span>` : `<span class="muted">no pod</span>`,
      s.replicas == null ? "" : (s.replicas === 0 ? badge("paused", "done") : esc(s.replicas)),
      `<span class="mono muted">${esc(s.service || "")}</span>`,
      age(s.created),
    ]);
    const generic = (rows) => table(["Namespace", "Name", "Ready", "Age"], rows.map((r) => [
      esc(r.namespace), esc(r.name), r.ready ? badge(r.ready === "True" ? "Ready" : (r.reason || r.ready), r.ready === "True" ? "ok" : "warn") : "", age(r.created),
    ])) || `<div class="empty">None.</div>`;

    el.innerHTML = `
      ${(v.errors || []).map((e) => errorBox(e)).join("")}
      <p class="muted">Agent Sandbox API: ${esc(v.api.coreVersion)}${v.api.extensionsVersion ? ` · extensions ${esc(v.api.extensionsVersion)}` : ""}</p>
      <h3>Sandboxes</h3>
      ${table(["Namespace", "Name", "Ready", "Isolation", "Pod", "Replicas", "Service", "Age"], sbRows,
        (i) => (v.sandboxes[i].pod ? `class="clickable" data-i="${i}"` : "")) || `<div class="empty">No sandboxes in scope.</div>`}
      <h3>Claims</h3>${generic(v.claims)}
      <h3>Templates</h3>${generic(v.templates)}
      <h3>Warm pools</h3>${generic(v.warmPools)}`;
    el.querySelectorAll("tr[data-i]").forEach((tr) => {
      tr.addEventListener("click", () => openPod(v.sandboxes[Number(tr.dataset.i)].pod));
    });
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

// ---------- Findings ----------
async function renderFindings() {
  try {
    const r = await api(`/api/findings${qs()}`);
    const sev = { critical: "bad", warning: "warn", info: "info" };
    $("findingTable").innerHTML = (r.error ? errorBox(r.error) : "") + (table(
      ["Severity", "Reason", "Resource", "Message"],
      r.findings.map((f) => [
        badge(f.severity, sev[f.severity] || "info"),
        esc(f.reason),
        `${esc(f.resource.kind)} <span class="muted">${esc(f.resource.namespace ? f.resource.namespace + "/" : "")}</span>${esc(f.resource.name)}`,
        esc(f.message),
      ]),
    ) || `<div class="empty">✅ No problems detected in scope.</div>`);
  } catch (e) {
    $("findingTable").innerHTML = errorBox(e);
  }
}

async function diagnose() {
  const btn = $("diagnose");
  btn.disabled = true;
  btn.textContent = "Diagnosing…";
  try {
    const d = await api(`/api/diagnose${qs()}`, { method: "POST" });
    $("diagnosis").innerHTML = `<div class="diagnosis"><dl>
      <dt>Summary</dt><dd>${esc(d.summary)}</dd>
      ${d.rootCause ? `<dt>Root cause</dt><dd>${esc(d.rootCause)}</dd><dt>Confidence</dt><dd>${Math.round((d.confidence || 0) * 100)}%</dd>` : ""}
      <dt>Model</dt><dd class="muted">${esc(d.model)}</dd></dl></div>`;
  } catch (e) {
    $("diagnosis").innerHTML = errorBox(e);
  } finally {
    btn.disabled = false;
    btn.textContent = "Diagnose with AI";
  }
}

// ---------- Audit ----------
async function renderAudit() {
  const el = $("audit");
  try {
    const entries = await api("/api/audit");
    const note = state.config && state.config.enableActions
      ? `Actions are <strong>enabled</strong>. Each one is listed here and printed to the kz dashboard log.`
      : `Read-only mode. Start with <code>kz dashboard --enable-actions</code> to allow changes.`;
    el.innerHTML = `<p class="muted">${note}</p>` + (table(
      ["Time", "Action", "Target", "Result"],
      entries.map((e) => [
        esc(new Date(e.time).toLocaleString()), esc(e.action), esc(e.target),
        e.result === "ok" ? badge("ok", "ok") : `${badge("failed", "bad")} <span class="muted">${esc(e.error)}</span>`,
      ]),
    ) || `<div class="empty">No actions taken in this session.</div>`);
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

// ---------- shell ----------
const renderers = { overview: renderOverview, pods: renderPods, agents: renderAgents, findings: renderFindings, audit: renderAudit };

function refresh() {
  return renderers[state.tab]();
}

function setTab(tab) {
  state.tab = tab;
  document.querySelectorAll("#tabs button").forEach((b) => b.classList.toggle("active", b.dataset.tab === tab));
  document.querySelectorAll(".view").forEach((v) => v.classList.toggle("active", v.id === tab));
  refresh();
}

function schedule() {
  clearInterval(state.timer);
  // Findings and AI diagnosis are not auto-refreshed: they can be slow or cost money.
  if ($("auto").checked) state.timer = setInterval(() => { if (state.tab !== "findings") refresh(); }, 5000);
}

async function init() {
  try {
    state.config = await api("/api/config");
    const c = state.config;
    $("cluster").innerHTML = `${esc(c.server || "in-cluster")} · ${esc(c.kubernetesVersion || "")} · kz ${esc(c.version)}
      · ${c.enableActions ? badge("actions enabled", "warn") : badge("read-only", "ok")}`;
  } catch (e) {
    $("cluster").textContent = `Cannot reach cluster: ${e.message}`;
  }
  try {
    const nss = await api("/api/namespaces");
    $("ns").insertAdjacentHTML("beforeend", nss.map((n) => `<option>${esc(n)}</option>`).join(""));
  } catch (_) { /* namespace list is optional (RBAC may forbid it) */ }

  document.querySelectorAll("#tabs button").forEach((b) => b.addEventListener("click", () => setTab(b.dataset.tab)));
  $("ns").addEventListener("change", () => { state.ns = $("ns").value; refresh(); });
  $("refresh").addEventListener("click", refresh);
  $("auto").addEventListener("change", schedule);
  $("podFilter").addEventListener("input", drawPods);
  $("podProblems").addEventListener("change", drawPods);
  $("podAgents").addEventListener("change", drawPods);
  $("diagnose").addEventListener("click", diagnose);
  $("drawerClose").addEventListener("click", closeDrawer);
  document.addEventListener("keydown", (e) => { if (e.key === "Escape") closeDrawer(); });

  setTab("overview");
  schedule();
}

init();

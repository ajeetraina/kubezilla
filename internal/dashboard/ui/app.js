// KubeZilla dashboard — a control plane for your cluster in one binary.
// Plain JS, no build step: the file is embedded in the kz binary.
"use strict";

const state = {
  tab: "overview",
  ns: "",
  config: null,
  pods: [],
  kinds: [],
  timer: null,
  drawerCleanup: null,
  podChats: {},        // "ns/name" -> [{role, content}]
  clusterChat: [],
  llm: null,
  presets: [],
};

const $ = (id) => document.getElementById(id);
const canAct = () => !!(state.config && state.config.enableActions);

// ---------- utils ----------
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
const badge = (text, kind) => `<span class="badge b-${esc(kind)}">${esc(text)}</span>`;
const qs = (extra = {}) => {
  const p = new URLSearchParams(extra);
  if (state.ns) p.set("namespace", state.ns);
  const s = p.toString();
  return s ? `?${s}` : "";
};
const enc = encodeURIComponent;

async function api(path, opts = {}) {
  const init = { ...opts, headers: { ...(opts.headers || {}) } };
  if (init.json !== undefined) {
    init.body = JSON.stringify(init.json);
    init.headers["Content-Type"] = "application/json";
    init.method = init.method || "POST";
    delete init.json;
  }
  if (init.method && init.method !== "GET") init.headers["X-KubeZilla"] = "1";
  const res = await fetch(path, init);
  if (res.status === 401 && state.config?.login !== false) { location.href = "/auth/login"; throw new Error("sign in required"); }
  const type = res.headers.get("Content-Type") || "";
  const body = type.includes("application/json") ? await res.json() : await res.text();
  if (!res.ok) throw new Error((body && body.error) || body || res.statusText);
  return body;
}

function toast(msg, bad = false) {
  const t = $("toast");
  t.textContent = msg;
  t.className = "toast" + (bad ? " bad" : "");
  t.hidden = false;
  clearTimeout(toast.timer);
  toast.timer = setTimeout(() => { t.hidden = true; }, 3500);
}

const errorBox = (err) => `<div class="error">${esc(err.message || err)}</div>`;

function table(headers, rows, rowAttrs = () => "") {
  if (!rows.length) return "";
  return `<table><thead><tr>${headers.map((h) => `<th>${esc(h)}</th>`).join("")}</tr></thead>
    <tbody>${rows.map((r, i) => `<tr ${rowAttrs(i)}>${r.map((c) => `<td>${c}</td>`).join("")}</tr>`).join("")}</tbody></table>`;
}

function isolationBadge(iso, privileged) {
  const kind = iso === "runc" ? "warn" : iso === "unknown" ? "done" : "ok";
  return badge(iso, kind) + (privileged ? " " + badge("privileged", "bad") : "");
}

// Two-click confirm on a button instead of a blocking dialog.
function armed(btn, label = "Click again to confirm") {
  if (btn.dataset.armed === "1") return true;
  const orig = btn.textContent;
  btn.dataset.armed = "1";
  btn.textContent = label;
  setTimeout(() => { btn.dataset.armed = ""; btn.textContent = orig; }, 4000);
  return false;
}

const readOnlyTitle = "The dashboard is read-only (started with --read-only)";
const actAttr = () => (canAct() ? "" : `disabled title="${readOnlyTitle}"`);

// Minimal, safe Markdown for model replies: escape first, then format.
function md(src) {
  const parts = String(src || "").split(/```[\w-]*\n?/);
  return parts.map((part, i) => {
    if (i % 2 === 1) return `<pre><code>${esc(part.replace(/\n$/, ""))}</code></pre>`;
    const inline = (s) => esc(s)
      .replace(/`([^`]+)`/g, "<code>$1</code>")
      .replace(/\*\*([^*]+)\*\*/g, "<strong>$1</strong>");
    let html = "", list = null;
    const flush = () => { if (list) { html += `<${list}>${listItems.join("")}</${list}>`; list = null; listItems = []; } };
    let listItems = [];
    for (const raw of part.split("\n")) {
      const line = raw.trimEnd();
      let m;
      if ((m = line.match(/^\s*[-*]\s+(.*)/))) { if (list !== "ul") { flush(); list = "ul"; } listItems.push(`<li>${inline(m[1])}</li>`); continue; }
      if ((m = line.match(/^\s*\d+[.)]\s+(.*)/))) { if (list !== "ol") { flush(); list = "ol"; } listItems.push(`<li>${inline(m[1])}</li>`); continue; }
      flush();
      if ((m = line.match(/^#{1,4}\s+(.*)/))) html += `<p><strong>${inline(m[1])}</strong></p>`;
      else if (line.trim()) html += `<p>${inline(line)}</p>`;
    }
    flush();
    return html;
  }).join("");
}

// ---------- charts ----------
function donut(segments, size = 120, label = "") {
  const total = segments.reduce((a, s) => a + s.value, 0);
  const r = size / 2 - 10, c = 2 * Math.PI * r;
  let offset = 0;
  const arcs = total === 0
    ? `<circle r="${r}" cx="${size / 2}" cy="${size / 2}" fill="none" stroke="#262c39" stroke-width="14"/>`
    : segments.filter((s) => s.value > 0).map((s) => {
      const len = (s.value / total) * c;
      const el = `<circle r="${r}" cx="${size / 2}" cy="${size / 2}" fill="none" stroke="${s.color}" stroke-width="14"
        stroke-dasharray="${len} ${c - len}" stroke-dashoffset="${-offset}" transform="rotate(-90 ${size / 2} ${size / 2})"/>`;
      offset += len;
      return el;
    }).join("");
  return `<svg width="${size}" height="${size}" viewBox="0 0 ${size} ${size}" role="img">${arcs}
    <text x="50%" y="48%" text-anchor="middle" fill="#e7e9ef" font-size="22" font-weight="700">${total}</text>
    <text x="50%" y="64%" text-anchor="middle" fill="#8a93a8" font-size="11">${esc(label)}</text></svg>`;
}
const COLORS = { ok: "#22c55e", warn: "#eab308", bad: "#ef4444", done: "#64748b", info: "#3b82f6" };

function fmtBytes(b) {
  if (!b) return "0";
  const u = ["B", "KiB", "MiB", "GiB", "TiB"];
  let i = 0;
  while (b >= 1024 && i < u.length - 1) { b /= 1024; i++; }
  return `${b.toFixed(b < 10 && i > 0 ? 1 : 0)} ${u[i]}`;
}
function barRow(name, pct, right) {
  const p = Math.max(0, Math.min(100, pct || 0));
  return `<div class="bar-row"><div class="name" title="${esc(name)}">${esc(name)}</div>
    <div class="bar"><div class="${p > 80 ? "hot" : ""}" style="width:${p}%"></div></div><div class="muted">${right}</div></div>`;
}

// ---------- Overview ----------
async function renderOverview() {
  const el = $("overview");
  try {
    const [ov, pods, metrics, events] = await Promise.all([
      api(`/api/overview${qs()}`), api(`/api/pods${qs()}`),
      api(`/api/metrics${qs()}`).catch(() => ({ available: false })),
      api(`/api/events${qs()}`).catch(() => []),
    ]);
    const h = ov.pods.byHealth || {}, f = ov.findings || {}, a = ov.agents;
    const findTotal = (f.critical || 0) + (f.warning || 0) + (f.info || 0);
    const agentSub = !a.installed ? "Agent Sandbox not installed" : `${a.ready} ready · ${a.privileged} privileged · ${a.unisolated} unisolated`;
    const bad = pods.filter((p) => p.health === "bad" || p.health === "warn");
    const warnings = events.filter((e) => e.type === "Warning").slice(0, 8);

    let usage = "";
    if (metrics.available) {
      usage = `<div class="bars">${metrics.nodes.map((n) => barRow(n.name, n.cpuPct, `CPU ${n.cpuMilli}m · ${Math.round(n.cpuPct)}%`)
        + barRow("", n.memPct, `Mem ${fmtBytes(n.memoryBytes)} · ${Math.round(n.memPct)}%`)).join("")}</div>
        ${metrics.pods.length ? `<h4 style="margin-top:16px">Top pods by CPU</h4><div class="bars">${(() => {
          const top = Math.max(...metrics.pods.map((p) => p.cpuMilli), 1);
          return metrics.pods.slice(0, 6).map((p) => barRow(p.name, (100 * p.cpuMilli) / top, `${p.cpuMilli}m · ${fmtBytes(p.memoryBytes)}`)).join("");
        })()}</div>` : ""}`;
    } else {
      usage = `<div class="muted">${esc(metrics.hint || "metrics-server is not installed.")}</div>`;
    }

    el.innerHTML = `
      ${(ov.errors || []).map(errorBox).join("")}
      <div class="cards">
        <div class="card clickable" data-go="topology"><div class="label">Nodes</div><div class="value">${ov.nodes.ready}/${ov.nodes.total}</div><div class="sub">ready</div></div>
        <div class="card clickable ${h.bad ? "alert" : ""}" data-go="pods"><div class="label">Pods</div><div class="value">${ov.pods.total}</div>
          <div class="sub">${h.ok || 0} healthy · ${h.warn || 0} pending · ${h.bad || 0} failing</div></div>
        <div class="card clickable ${a.privileged || a.unisolated ? "alert" : ""}" data-go="agents"><div class="label">AI agents</div><div class="value">${a.total}</div><div class="sub">${esc(agentSub)}</div></div>
        <div class="card clickable ${f.critical ? "alert" : ""}" data-go="findings"><div class="label">Findings</div><div class="value">${findTotal}</div>
          <div class="sub">${f.critical || 0} critical · ${f.warning || 0} warning</div></div>
      </div>
      <div class="grid2">
        <div class="panel"><h4>Pod health</h4><div class="donut-row">
          ${donut([{ value: h.ok || 0, color: COLORS.ok }, { value: h.warn || 0, color: COLORS.warn }, { value: h.bad || 0, color: COLORS.bad }, { value: h.done || 0, color: COLORS.done }], 130, "pods")}
          <div class="legend-list"><div><i class="ok"></i>Healthy ${h.ok || 0}</div><div><i class="warn"></i>Pending / not ready ${h.warn || 0}</div>
            <div><i class="bad"></i>Failing ${h.bad || 0}</div><div><i class="done"></i>Completed ${h.done || 0}</div></div></div></div>
        <div class="panel"><h4>Findings by severity</h4><div class="donut-row">
          ${donut([{ value: f.critical || 0, color: COLORS.bad }, { value: f.warning || 0, color: COLORS.warn }, { value: f.info || 0, color: COLORS.info }], 130, "findings")}
          <div class="legend-list"><div><i class="bad"></i>Critical ${f.critical || 0}</div><div><i class="warn"></i>Warning ${f.warning || 0}</div><div><i class="info"></i>Info ${f.info || 0}</div>
          <div><button type="button" class="small" data-go="findings">Diagnose with AI →</button></div></div></div></div>
        <div class="panel"><h4>Resource usage</h4>${usage}</div>
        <div class="panel"><h4>Recent warnings</h4>${warnings.length
          ? warnings.map((e) => `<div style="margin-bottom:8px"><span class="warnline">${esc(e.reason)}</span> <span class="muted">${esc(e.namespace)}/${esc(e.object)} · ${age(e.time)}</span><div>${esc(e.message)}</div></div>`).join("")
          : `<div class="muted">No warning events. 🦖</div>`}</div>
      </div>
      <h3>Needs attention</h3>
      <div id="attention">${bad.length ? podTable(bad) : `<div class="empty">No failing or pending pods in scope.</div>`}</div>`;
    wirePodRows($("attention"), bad);
    el.querySelectorAll("[data-go]").forEach((c) => c.addEventListener("click", () => setTab(c.dataset.go)));
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

// ---------- Topology ----------
const LAYERS = ["Ingress", "Service", "Workload", "Pod", "Node"];
const LAYER_TITLES = ["Ingresses", "Services", "Workloads", "Pods", "Nodes"];
async function renderTopology() {
  const el = $("topoCanvas");
  try {
    const g = await api(`/api/topology${qs()}`);
    if (!g.nodes.length) { el.innerHTML = `<div class="empty">Nothing to draw in this scope.</div>`; return; }
    const W = 200, H = 34, GAP = 10, COLW = 236, TOP = 44;
    const all = LAYERS.map(() => []);
    // Order pods by their workload, workloads by their service, to cut crossings.
    const parents = {};
    g.edges.forEach((e) => { (parents[e.to] = parents[e.to] || []).push(e.from); });
    g.nodes.forEach((n) => all[n.layer].push(n));
    // Drop empty columns (e.g. no Ingresses) so the graph stays compact.
    const used = LAYERS.map((t, i) => i).filter((i) => all[i].length);
    const cols = used.map((i) => all[i]);
    const pos = {};
    cols.forEach((col, li) => {
      if (li > 0) {
        col.sort((a, b) => {
          const pa = Math.min(...(parents[a.id] || []).map((p) => pos[p]?.y ?? 1e9), 1e9);
          const pb = Math.min(...(parents[b.id] || []).map((p) => pos[p]?.y ?? 1e9), 1e9);
          return pa - pb || a.id.localeCompare(b.id);
        });
      }
      col.forEach((n, i) => { pos[n.id] = { x: 20 + li * COLW, y: TOP + i * (H + GAP), n }; });
    });
    // Nodes in the last column should follow their pods.
    const height = TOP + Math.max(...cols.map((c) => c.length)) * (H + GAP) + 20;
    const width = 20 + cols.length * COLW;
    const edges = g.edges.filter((e) => pos[e.from] && pos[e.to]).map((e) => {
      const a = pos[e.from], b = pos[e.to];
      const x1 = a.x + W, y1 = a.y + H / 2, x2 = b.x, y2 = b.y + H / 2, mx = (x1 + x2) / 2;
      return `<path data-from="${esc(e.from)}" data-to="${esc(e.to)}" d="M${x1},${y1} C${mx},${y1} ${mx},${y2} ${x2},${y2}"/>`;
    }).join("");
    const boxes = Object.values(pos).map(({ x, y, n }) => {
      const color = COLORS[n.health] || COLORS.ok;
      const name = n.name.length > 25 ? n.name.slice(0, 24) + "…" : n.name;
      return `<g class="tn" data-id="${esc(n.id)}" transform="translate(${x},${y})">
        <rect width="${W}" height="${H}"></rect><rect class="hb" width="4" height="${H}" style="fill:${color}"></rect>
        <text x="12" y="14" class="kind">${esc(n.kind)}${n.info ? " · " + esc(n.info.slice(0, 20)) : ""}</text>
        <text x="12" y="28">${esc(name)}</text><title>${esc(n.namespace ? n.namespace + "/" : "")}${esc(n.name)}</title></g>`;
    }).join("");
    const titles = used.map((l, i) => `<text class="col-title" x="${20 + i * COLW}" y="24">${LAYER_TITLES[l]}</text>`).join("");
    el.innerHTML = (g.truncated ? `<div class="note">Showing the first 600 pods — pick a namespace to see everything.</div>` : "")
      + `<svg width="${width}" height="${height}">${titles}${edges}${boxes}</svg>`;
    const byId = Object.fromEntries(g.nodes.map((n) => [n.id, n]));
    el.querySelectorAll(".tn").forEach((t) => {
      const id = t.dataset.id;
      t.addEventListener("mouseenter", () => el.querySelectorAll("path").forEach((p) => p.classList.toggle("hl", p.dataset.from === id || p.dataset.to === id)));
      t.addEventListener("mouseleave", () => el.querySelectorAll("path.hl").forEach((p) => p.classList.remove("hl")));
      t.addEventListener("click", () => openTopoNode(byId[id]));
    });
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

const KIND_GVR = {
  Deployment: { group: "apps", version: "v1", resource: "deployments", namespaced: true },
  StatefulSet: { group: "apps", version: "v1", resource: "statefulsets", namespaced: true },
  DaemonSet: { group: "apps", version: "v1", resource: "daemonsets", namespaced: true },
  ReplicaSet: { group: "apps", version: "v1", resource: "replicasets", namespaced: true },
  CronJob: { group: "batch", version: "v1", resource: "cronjobs", namespaced: true },
  Job: { group: "batch", version: "v1", resource: "jobs", namespaced: true },
  Service: { group: "", version: "v1", resource: "services", namespaced: true },
  Ingress: { group: "networking.k8s.io", version: "v1", resource: "ingresses", namespaced: true },
  Node: { group: "", version: "v1", resource: "nodes", namespaced: false },
};

async function openTopoNode(n) {
  if (n.kind === "Pod") {
    const pods = await api(`/api/pods?namespace=${enc(n.namespace)}`);
    const p = pods.find((x) => x.name === n.name);
    if (p) openPod(p);
    return;
  }
  let gvr = KIND_GVR[n.kind];
  if (!gvr && n.kind === "Sandbox" && state.config.agentAPI?.coreVersion) {
    gvr = { group: "agents.x-k8s.io", version: state.config.agentAPI.coreVersion, resource: "sandboxes", namespaced: true };
  }
  if (gvr) openResource({ ...gvr, kind: n.kind }, { namespace: n.namespace, name: n.name });
}

// ---------- Pods ----------
function podTable(pods) {
  return table(
    ["Namespace", "Name", "Status", "Ready", "Restarts", "Isolation", "Node", "Age", ""],
    pods.map((p, i) => [
      esc(p.namespace),
      `${esc(p.name)}${p.sandbox ? ` ${badge("agent", "info")}` : ""}`,
      badge(p.status, p.health),
      esc(p.ready),
      p.restarts > 0 ? `<span class="warnline">${p.restarts}</span>` : "0",
      isolationBadge(p.isolation, p.privileged),
      `<span class="muted">${esc(p.node)}</span>`,
      age(p.created),
      `<span class="actions">${p.health === "bad" ? `<button class="small fix" data-act="fix" data-i="${i}" type="button" title="Compile a safe, reversible fix">🛠 Fix it</button>` : ""}
       <button class="small" data-act="chat" data-i="${i}" type="button" title="Talk to this pod">✧ Chat</button>
       <button class="small" data-act="terminal" data-i="${i}" type="button" ${actAttr()}>›_ Shell</button>
       <button class="small" data-act="logs" data-i="${i}" type="button">Logs</button></span>`,
    ]),
    (i) => `class="clickable" data-i="${i}"`,
  ) || `<div class="empty">No pods in scope.</div>`;
}

function wirePodRows(container, pods) {
  container.querySelectorAll("tr[data-i]").forEach((tr) => {
    tr.addEventListener("click", () => openPod(pods[Number(tr.dataset.i)]));
  });
  container.querySelectorAll("button[data-act]").forEach((b) => {
    b.addEventListener("click", (e) => {
      e.stopPropagation();
      const p = pods[Number(b.dataset.i)];
      if (b.dataset.act === "fix") openFix({ kind: "Pod", namespace: p.namespace, name: p.name });
      else openPod(p, b.dataset.act);
    });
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
  const pods = state.pods.filter((p) => {
    if ($("podProblems").checked && !(p.health === "bad" || p.health === "warn")) return false;
    if ($("podAgents").checked && !p.sandbox) return false;
    return !q || [p.namespace, p.name, p.status, p.node].some((v) => (v || "").toLowerCase().includes(q));
  });
  $("podTable").innerHTML = podTable(pods);
  wirePodRows($("podTable"), pods);
}

// ---------- Drawer ----------
function openDrawer({ kind, title, tabs, initial }) {
  closeDrawer(false);
  $("drawerKind").textContent = kind;
  $("drawerTitle").textContent = title;
  $("drawerTabs").innerHTML = tabs.map((t) => `<button type="button" data-t="${t.id}">${esc(t.label)}</button>`).join("");
  const show = (id) => {
    if (state.drawerCleanup) { state.drawerCleanup(); state.drawerCleanup = null; }
    $("drawerTabs").querySelectorAll("button").forEach((b) => b.classList.toggle("active", b.dataset.t === id));
    const body = $("drawerBody");
    body.innerHTML = "";
    tabs.find((t) => t.id === id).render(body);
  };
  $("drawerTabs").querySelectorAll("button").forEach((b) => b.addEventListener("click", () => show(b.dataset.t)));
  $("drawer").hidden = false;
  show(tabs.some((t) => t.id === initial) ? initial : tabs[0].id);
}

function closeDrawer(hide = true) {
  if (state.drawerCleanup) { state.drawerCleanup(); state.drawerCleanup = null; }
  if (hide) $("drawer").hidden = true;
}

const podGVR = { group: "", version: "v1", resource: "pods", namespaced: true, kind: "Pod" };

function openPod(p, initial = "overview") {
  const tabs = [
    { id: "overview", label: "Overview", render: (b) => podOverview(b, p) },
    { id: "logs", label: "Logs", render: (b) => podLogs(b, p) },
    { id: "terminal", label: "Terminal", render: (b) => podTerminal(b, p) },
    { id: "chat", label: "✧ Chat", render: (b) => podChat(b, p) },
    { id: "forward", label: "⇄ Forward", render: (b) => forwardTab(b, { kind: "pod", namespace: p.namespace, name: p.name }) },
    { id: "yaml", label: "YAML", render: (b) => yamlView(b, podGVR, p) },
    { id: "events", label: "Events", render: (b) => objectEvents(b, "Pod", p) },
  ];
  openDrawer({ kind: p.sandbox ? "Pod · Agent Sandbox" : "Pod", title: `${p.namespace}/${p.name}`, tabs, initial });
}

function podOverview(body, p) {
  body.innerHTML = `
    <dl class="kv">
      <dt>Status</dt><dd>${badge(p.status, p.health)}</dd>
      <dt>Ready</dt><dd>${esc(p.ready)} · ${p.restarts} restarts</dd>
      <dt>Node</dt><dd>${esc(p.node || "—")}</dd>
      <dt>Isolation</dt><dd>${isolationBadge(p.isolation, p.privileged)}</dd>
      ${p.sandbox ? `<dt>Agent Sandbox</dt><dd>${esc(p.sandbox)}</dd>` : ""}
      <dt>Containers</dt><dd>${(p.containers || []).map((c) => `<code>${esc(c)}</code>`).join(" ")}</dd>
      <dt>Age</dt><dd>${age(p.created)}</dd>
    </dl>
    <div class="toolbar">
      ${p.health === "bad" || p.restarts > 0 ? `<button type="button" id="goFix" class="primary">🛠 Fix it</button>` : ""}
      <button type="button" id="goChat" ${p.health === "bad" ? "" : `class="primary"`}>✧ Talk to this pod</button>
      <button type="button" id="goShell" ${actAttr()}>›_ Open shell</button>
      <button type="button" id="podDelete" class="danger" ${actAttr()}>Delete pod</button>
    </div>
    <p class="muted">Deleting a pod that belongs to a Deployment, StatefulSet or Sandbox makes its controller recreate it — a quick "restart".</p>`;
  const tabBtn = (id) => $("drawerTabs").querySelector(`[data-t="${id}"]`).click();
  $("goChat").addEventListener("click", () => tabBtn("chat"));
  $("goFix")?.addEventListener("click", () => openFix({ kind: "Pod", namespace: p.namespace, name: p.name }));
  $("goShell").addEventListener("click", () => tabBtn("terminal"));
  $("podDelete").addEventListener("click", async (e) => {
    if (!armed(e.target)) return;
    try {
      await api(`/api/pods/${enc(p.namespace)}/${enc(p.name)}/delete`, { method: "POST" });
      toast(`Deleted pod ${p.name}`);
      closeDrawer();
      refresh();
    } catch (err) { toast(err.message, true); }
  });
}

function podLogs(body, p) {
  body.innerHTML = `
    <div class="toolbar">
      <label>Container <select id="logContainer">${(p.containers || []).map((c) => `<option>${esc(c)}</option>`).join("")}</select></label>
      <label class="toggle"><input type="checkbox" id="logPrevious"> Previous run</label>
      <label class="toggle"><input type="checkbox" id="logFollow" checked> Follow</label>
      <button id="logReload" type="button">Reload</button>
    </div>
    <pre class="logs" id="logs">loading…</pre>`;
  const load = async () => {
    const c = $("logContainer")?.value;
    if (c === undefined) return;
    try {
      const text = await api(`/api/pods/${enc(p.namespace)}/${enc(p.name)}/logs?tail=800&container=${enc(c)}${$("logPrevious").checked ? "&previous=true" : ""}`);
      const pre = $("logs");
      const atBottom = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 30;
      pre.textContent = text || "(no output)";
      if (atBottom || pre.dataset.first !== "1") { pre.scrollTop = pre.scrollHeight; pre.dataset.first = "1"; }
    } catch (e) { $("logs").textContent = `Could not load logs: ${e.message}`; }
  };
  $("logReload").addEventListener("click", load);
  $("logContainer").addEventListener("change", load);
  $("logPrevious").addEventListener("change", load);
  load();
  const t = setInterval(() => { if ($("logFollow")?.checked) load(); }, 3000);
  state.drawerCleanup = () => clearInterval(t);
}

function podTerminal(body, p) {
  if (!canAct()) {
    body.innerHTML = `<div class="empty">${readOnlyTitle}. Restart <code>kz dashboard</code> without <code>--read-only</code> to open a shell.</div>`;
    return;
  }
  body.innerHTML = `
    <div class="toolbar">
      <label>Container <select id="termContainer">${(p.containers || []).map((c) => `<option>${esc(c)}</option>`).join("")}</select></label>
      <button type="button" id="termConnect">Reconnect</button>
      <span class="muted">Runs bash (or sh) in the container with your kubeconfig, like <code>kubectl exec -it</code>. Audited.</span>
    </div>
    <div class="term" id="term"></div>`;
  let ws = null, term = null, ro = null;
  const stop = () => {
    if (ws) { ws.onclose = null; ws.close(); ws = null; }
    if (ro) { ro.disconnect(); ro = null; }
    if (term) { term.dispose(); term = null; }
  };
  const start = () => {
    stop();
    const el = $("term");
    el.innerHTML = "";
    term = new window.Terminal({ cursorBlink: true, fontSize: 13, convertEol: false,
      fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", theme: { background: "#07090c" } });
    const fit = new window.FitAddon.FitAddon();
    term.loadAddon(fit);
    term.open(el);
    fit.fit();
    const proto = location.protocol === "https:" ? "wss" : "ws";
    ws = new WebSocket(`${proto}://${location.host}/api/pods/${enc(p.namespace)}/${enc(p.name)}/exec?container=${enc($("termContainer").value)}`);
    ws.binaryType = "arraybuffer";
    const sendSize = () => { if (ws && ws.readyState === 1) ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows })); };
    ws.onopen = () => { sendSize(); term.focus(); };
    ws.onmessage = (e) => term.write(typeof e.data === "string" ? e.data : new Uint8Array(e.data));
    ws.onclose = (e) => term && term.write(`\r\n\x1b[90m[session closed${e.reason ? ": " + e.reason : ""}]\x1b[0m\r\n`);
    term.onData((d) => { if (ws && ws.readyState === 1) ws.send(JSON.stringify({ type: "stdin", data: d })); });
    ro = new ResizeObserver(() => { try { fit.fit(); sendSize(); } catch (_) { /* closing */ } });
    ro.observe(el);
  };
  $("termConnect").addEventListener("click", start);
  $("termContainer").addEventListener("change", start);
  start();
  state.drawerCleanup = stop;
}

// ---------- Chat (pod + cluster) ----------
function chatUI(body, { history, endpoint, suggestions, placeholder, intro }) {
  body.innerHTML = `<div class="chat">
    ${state.llm && !state.llm.configured ? `<div class="note">No model configured yet. <a href="#" id="toSettings">Pick one in Settings</a> — Claude, OpenAI, Gemini, Hugging Face or a local runner (Ollama, Docker Model Runner, LM Studio, vLLM).</div>` : ""}
    <div class="chat-log" id="chatLog"></div>
    <div class="chips" id="chatChips">${suggestions.map((s) => `<button type="button">${esc(s)}</button>`).join("")}</div>
    <div class="chat-input"><textarea id="chatIn" placeholder="${esc(placeholder)}"></textarea><button type="button" class="primary" id="chatSend">Send</button></div>
  </div>`;
  const log = $("chatLog");
  const draw = () => {
    log.innerHTML = (history.length ? "" : `<div class="msg assistant">${md(intro)}</div>`)
      + history.map((m) => `<div class="msg ${m.role}${m.thinking ? " thinking" : ""}">${m.role === "user" ? esc(m.content) : md(m.content)}${m.meta ? `<div class="meta">${esc(m.meta)}</div>` : ""}</div>`).join("");
    log.scrollTop = log.scrollHeight;
  };
  // Replies stream in token by token; the Send button becomes Stop meanwhile.
  let ctrl = null, raf = 0;
  const redraw = () => { if (!raf) raf = requestAnimationFrame(() => { raf = 0; if ($("chatLog")) draw(); }); };
  const sendBtn = (busy) => { const b = $("chatSend"); if (b) { b.textContent = busy ? "■ Stop" : "Send"; b.classList.toggle("danger", busy); } };
  const send = async (text) => {
    text = (text || "").trim();
    if (!text || ctrl) return;
    $("chatIn").value = "";
    history.push({ role: "user", content: text });
    const pending = { role: "assistant", content: "Thinking… (reading live state)", thinking: true };
    history.push(pending);
    draw();
    ctrl = new AbortController();
    sendBtn(true);
    try {
      const msgs = history.filter((m) => !m.thinking && !m.error).map(({ role, content }) => ({ role, content }));
      const r = await streamChat(endpoint, msgs, ctrl.signal, (sofar) => { Object.assign(pending, { content: sofar, thinking: false }); redraw(); });
      Object.assign(pending, { content: r.reply, thinking: false, meta: `${r.model} · ${(r.latencyMs / 1000).toFixed(1)}s · ${Math.round(r.contextBytes / 1024)} KiB of live context` });
    } catch (e) {
      if (e.name === "AbortError") {
        const partial = !pending.thinking && pending.content;
        Object.assign(pending, partial ? { meta: "stopped" } : { content: "_(stopped)_", thinking: false, error: true });
      } else {
        Object.assign(pending, { content: `⚠️ ${e.message}`, thinking: false, error: true });
      }
    }
    ctrl = null;
    sendBtn(false);
    if ($("chatLog")) draw();
  };
  $("chatSend").addEventListener("click", () => (ctrl ? ctrl.abort() : send($("chatIn").value)));
  $("chatIn").addEventListener("keydown", (e) => { if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); send($("chatIn").value); } });
  $("chatChips").querySelectorAll("button").forEach((b) => b.addEventListener("click", () => send(b.textContent)));
  $("toSettings")?.addEventListener("click", (e) => { e.preventDefault(); closeDrawer(); setTab("settings"); });
  draw();
  $("chatIn").focus();
}

function podChat(body, p) {
  const key = `${p.namespace}/${p.name}`;
  state.podChats[key] = state.podChats[key] || [];
  chatUI(body, {
    history: state.podChats[key],
    endpoint: `/api/pods/${enc(p.namespace)}/${enc(p.name)}/chat`,
    placeholder: `Ask ${p.name} anything — Enter to send`,
    intro: `Hi, I'm **${p.name}**. Each question sends my live spec, status, events and recent logs (secrets redacted) to your model. Ask me why I'm unhappy, what I'm running, or what to check next.`,
    suggestions: p.health === "bad" || p.restarts > 0
      ? ["Why are you failing?", "Summarize your last crash", "How do I fix you?", "What do your logs say?"]
      : ["What are you running?", "Are you healthy?", "Summarize your logs", "Any security concerns in your spec?"],
  });
}

function renderAssistant() {
  const el = $("assistant");
  if (el.dataset.ready === state.ns + "|") return;
  el.dataset.ready = state.ns + "|";
  chatUI(el, {
    history: state.clusterChat,
    endpoint: `/api/chat${qs()}`,
    placeholder: "Ask about your cluster — Enter to send",
    intro: `Ask me about **${state.ns ? "namespace " + state.ns : "the whole cluster"}**. I see nodes, every pod's status and KubeZilla's findings. Open a pod and use **✧ Chat** to talk to a single pod with its logs.`,
    suggestions: ["What's broken right now?", "Which pods restart the most?", "Give me a health report", "What should I fix first?"],
  });
}


// ---------- Fix it ----------
const RISK = { low: "ok", medium: "warn", high: "bad", critical: "bad" };
const EVENT_ICON = { mint: "🔑", apply: "✏️", scope: "🛡️", verify: "🔎", rollback: "↩️", revoke: "🔑", done: "✅", error: "❌" };

function openFix(target) {
  openDrawer({
    kind: "Fix it",
    title: `${target.namespace}/${target.name}`,
    tabs: [{ id: "plan", label: "🛠 Plan & apply", render: (b) => fixView(b, target) }],
  });
}

async function fixView(body, target) {
  body.innerHTML = `<p class="muted">Compiling a typed remediation plan for ${esc(target.kind)} ${esc(target.namespace)}/${esc(target.name)}…</p>`;
  let job;
  try {
    job = await api("/api/fix/plan", { json: target });
  } catch (e) { body.innerHTML = errorBox(e); return; }
  if (!job.plan) {
    body.innerHTML = `<div class="note">${esc(job.reason)}</div>
      ${target.kind === "Pod" ? `<div class="toolbar"><button type="button" class="primary" id="fixAsk">✧ Ask the pod what to do</button></div>` : ""}`;
    $("fixAsk")?.addEventListener("click", async () => {
      const pods = await api(`/api/pods?namespace=${enc(target.namespace)}`);
      const p = pods.find((x) => x.name === target.name);
      if (p) openPod(p, "chat");
    });
    return;
  }
  const p = job.plan;
  body.innerHTML = `
    <div class="plan">
      <div class="plan-head">
        <span class="badge b-info">${esc(job.strategy)}</span>
        ${badge(`${p.risk} risk`, RISK[p.risk] || "warn")}
        <span class="muted">confidence ${Math.round(p.confidence * 100)}% · deployment <code>${esc(job.namespace)}/${esc(job.deployment)}</code></span>
      </div>
      <h3 class="plan-title">${esc(p.summary)}</h3>
      <p><strong>Root cause.</strong> ${esc(p.rootCause)}</p>
      ${p.actions.map((a) => `
        <div class="plan-action">
          <div><strong>${esc(a.type)}</strong> <code>${esc(a.target.resource)}/${esc(a.target.name)}</code> — ${esc(a.explain)}</div>
          <div class="grid-2">
            <div><div class="label">Patch</div><pre class="patch">${esc(prettyJSON(a.patch))}</pre></div>
            <div><div class="label">Rollback (applied automatically if verify fails)</div><pre class="patch rb">${esc(prettyJSON(a.rollback.patch))}</pre></div>
          </div>
          <div class="muted">Permission: <code>${esc(a.rbac.verbs.join(", "))}</code> on <code>${esc(a.rbac.resource)}/${esc((a.rbac.resourceNames || []).join(","))}</code> only</div>
        </div>`).join("")}
      <ul class="safety">
        <li>🔑 Runs as a throwaway ServiceAccount that can do <em>only</em> the permission above; its token expires in minutes and is revoked when done.</li>
        <li>🛡️ Before verifying, KubeZilla checks the same token is refused anything else.</li>
        <li>🔎 Verify: <code>${esc(p.verify.kind)}</code> — the rollout must complete and stay healthy for 30s (timeout ${p.verify.timeoutSeconds}s).</li>
        <li>↩️ If verify fails, the rollback is applied automatically. Every step lands in the Audit log.</li>
      </ul>
      <div class="toolbar">
        <button type="button" class="primary" id="fixApply" ${actAttr()}>Approve &amp; apply</button>
        <button type="button" id="fixCancel">Cancel</button>
      </div>
    </div>
    <div id="fixRun"></div>`;
  $("fixCancel").addEventListener("click", () => closeDrawer());
  $("fixApply").addEventListener("click", async (e) => {
    e.target.disabled = true;
    $("fixCancel").disabled = true;
    try {
      const started = await api(`/api/fix/${job.id}/apply`, { method: "POST" });
      drawRun(started);
      const t = setInterval(async () => {
        try {
          const st = await api(`/api/fix/${job.id}`);
          if (!$("fixRun")) { clearInterval(t); return; }
          drawRun(st);
          if (st.state !== "running") { clearInterval(t); refresh(); }
        } catch (err) { clearInterval(t); $("fixRun").innerHTML = errorBox(err); }
      }, 1500);
      state.drawerCleanup = () => clearInterval(t);
    } catch (err) {
      $("fixRun").innerHTML = errorBox(err);
      e.target.disabled = false;
    }
  });
}

function drawRun(st) {
  const banner = {
    running: `<div class="note">⏳ Applying and verifying… this takes about a minute.</div>`,
    verified: `<div class="note ok">✅ <strong>Fixed and verified.</strong> The rollout completed and stayed healthy.</div>`,
    "rolled-back": `<div class="error">↩️ <strong>Rolled back.</strong> The fix did not verify, so KubeZilla restored the previous spec. ${esc(st.error || "")}</div>`,
    failed: `<div class="error">❌ <strong>Not applied.</strong> ${esc(st.error || "")}</div>`,
  }[st.state] || "";
  $("fixRun").innerHTML = `${banner}<ol class="timeline">${st.events.map((e) => `
    <li class="${e.ok ? "" : "bad"}"><span class="t">${new Date(e.time).toLocaleTimeString()}</span>
      <span class="i">${e.ok ? EVENT_ICON[e.kind] || "•" : "❌"}</span> ${esc(e.message)}</li>`).join("")}
    ${st.state === "running" ? `<li class="muted"><span class="t"></span><span class="i">⋯</span> working</li>` : ""}</ol>`;
}

function prettyJSON(s) {
  try { return JSON.stringify(JSON.parse(s), null, 2); } catch (_) { return s; }
}

// ---------- Generic resources ----------
function gvrQS(gvr, extra = {}) {
  return new URLSearchParams({ group: gvr.group || "", version: gvr.version, resource: gvr.resource, ...extra }).toString();
}

function openResource(gvr, row) {
  const tabs = [
    { id: "yaml", label: "YAML", render: (b) => yamlView(b, gvr, row) },
    { id: "edit", label: "Edit", render: (b) => yamlEdit(b, gvr, row) },
    { id: "events", label: "Events", render: (b) => objectEvents(b, gvr.kind, row) },
  ];
  if (gvr.kind === "Secret" && row.namespace) tabs.unshift({ id: "values", label: "🔑 Values", render: (b) => secretEditor(b, row) });
  if (gvr.kind === "Service" && row.namespace) tabs.push({ id: "forward", label: "⇄ Forward", render: (b) => forwardTab(b, { kind: "service", namespace: row.namespace, name: row.name }) });
  openDrawer({ kind: gvr.kind, title: row.namespace ? `${row.namespace}/${row.name}` : row.name, tabs });
}

async function yamlView(body, gvr, row) {
  const isSecret = gvr.kind === "Secret";
  body.innerHTML = `<div class="toolbar">
      ${isSecret ? `<button type="button" id="reveal">Reveal values</button>` : ""}
      <button type="button" id="copyYaml">Copy</button>
      ${gvr.kind !== "Pod" ? `<button type="button" class="danger" id="resDelete" ${actAttr()}>Delete</button>` : ""}
    </div><pre class="logs" id="yaml">loading…</pre>`;
  const load = async (reveal) => {
    try {
      $("yaml").textContent = await api(`/api/resource/yaml?${gvrQS(gvr, { namespace: row.namespace || "", name: row.name, reveal: reveal ? "true" : "" })}`);
    } catch (e) { $("yaml").textContent = e.message; }
  };
  $("reveal")?.addEventListener("click", () => load(true));
  $("copyYaml").addEventListener("click", () => navigator.clipboard.writeText($("yaml").textContent).then(() => toast("Copied")));
  $("resDelete")?.addEventListener("click", async (e) => {
    if (!armed(e.target)) return;
    try {
      await api(`/api/resource/delete?${gvrQS(gvr, { namespace: row.namespace || "", name: row.name })}`, { method: "POST" });
      toast(`Deleted ${gvr.kind} ${row.name}`);
      closeDrawer();
      refresh();
    } catch (err) { toast(err.message, true); }
  });
  load(false);
}

async function yamlEdit(body, gvr, row) {
  body.innerHTML = `<div class="toolbar">
      <button type="button" id="editDry">Dry run</button>
      <button type="button" class="primary" id="editApply" ${actAttr()}>Apply changes</button>
      <span class="muted">Server-side apply. Dry run validates with the API server and admission webhooks without saving.</span>
    </div><div id="editResult"></div><textarea class="code" id="editor" spellcheck="false">loading…</textarea>`;
  try {
    $("editor").value = await api(`/api/resource/yaml?${gvrQS(gvr, { namespace: row.namespace || "", name: row.name, clean: "true", reveal: "true" })}`);
  } catch (e) { $("editor").value = `# ${e.message}`; }
  wireTabKey($("editor"));
  const run = (dryRun) => applyYAML($("editor").value, dryRun, $("editResult"), row.namespace);
  $("editDry").addEventListener("click", () => run(true));
  $("editApply").addEventListener("click", () => run(false));
}

async function objectEvents(body, kind, row) {
  body.innerHTML = `<div id="objEvents">loading…</div>`;
  try {
    const evs = await api(`/api/events?namespace=${enc(row.namespace || "")}`);
    const mine = evs.filter((e) => e.object === `${kind}/${row.name}`);
    $("objEvents").innerHTML = eventTable(mine) || `<div class="empty">No recent events for this ${esc(kind)}.</div>`;
  } catch (e) { $("objEvents").innerHTML = errorBox(e); }
}

async function loadKinds() {
  if (state.kinds.length) return;
  state.kinds = await api("/api/kinds");
  const groups = {};
  state.kinds.forEach((k, i) => { (groups[k.category] = groups[k.category] || []).push(`<option value="${i}">${esc(k.kind)}${k.group ? ` (${esc(k.group)})` : ""}</option>`); });
  const order = ["Workloads", "Network", "Config", "Storage", "Access", "Agent Sandbox", "Cluster", "Custom Resources"];
  $("kindSelect").innerHTML = order.filter((g) => groups[g]).map((g) => `<optgroup label="${g}">${groups[g].join("")}</optgroup>`).join("");
  const dep = state.kinds.findIndex((k) => k.kind === "Deployment");
  if (dep >= 0) $("kindSelect").value = String(dep);
}

async function renderResources() {
  try {
    await loadKinds();
    const k = state.kinds[Number($("kindSelect").value)];
    if (!k) return;
    const rows = await api(`/api/resources?${gvrQS(k, { namespaced: String(k.namespaced), namespace: k.namespaced ? state.ns : "" })}`);
    const q = $("resFilter").value.trim().toLowerCase();
    const shown = rows.filter((r) => !q || r.name.toLowerCase().includes(q) || (r.namespace || "").includes(q));
    $("resTable").innerHTML = table(
      [...(k.namespaced ? ["Namespace"] : []), "Name", "Status", "Info", "Age"],
      shown.map((r) => [...(k.namespaced ? [esc(r.namespace)] : []), esc(r.name),
        r.status ? badge(r.status, /^(Ready|Active|Bound|Running|Succeeded|ClusterIP|NodePort|LoadBalancer|Opaque)$/.test(r.status) ? "ok" : "warn") : "",
        `<span class="muted">${esc(r.info)}</span>`, age(r.created)]),
      (i) => `class="clickable" data-i="${i}"`,
    ) || `<div class="empty">No ${esc(k.resource)} in scope.</div>`;
    $("resTable").querySelectorAll("tr[data-i]").forEach((tr) => tr.addEventListener("click", () => openResource(k, shown[Number(tr.dataset.i)])));
  } catch (e) {
    $("resTable").innerHTML = errorBox(e);
  }
}

// ---------- Workloads ----------
async function renderWorkloads() {
  const el = $("workloads");
  try {
    const kinds = [["Deployment", "deployments"], ["StatefulSet", "statefulsets"], ["DaemonSet", "daemonsets"]];
    const lists = await Promise.all(kinds.map(([kind]) => api(`/api/resources?${gvrQS(KIND_GVR[kind], { namespaced: "true", namespace: state.ns })}`)));
    el.innerHTML = kinds.map(([kind, res], i) => `<h3>${kind}s</h3>` + (table(
      ["Namespace", "Name", "Ready", "Age", ""],
      lists[i].map((r, j) => {
        const [ready, want] = (r.info.match(/(\d+)\/(\d+)/) || [0, 0, 0]).slice(1).map(Number);
        const health = ready >= want ? "ok" : ready === 0 && want > 0 ? "bad" : "warn";
        return [esc(r.namespace), esc(r.name), badge(r.info || "—", health), age(r.created),
          `<span class="actions">${res !== "daemonsets" ? `<button class="small" data-a="down" ${actAttr()}>−</button><span class="mono"> ${want} </span><button class="small" data-a="up" ${actAttr()}>＋</button>` : ""}
          <button class="small" data-a="restart" ${actAttr()}>↻ Restart</button>
          <button class="small" data-a="logs">Logs</button>
          <button class="small" data-a="open">YAML</button></span>`];
      }),
      (j) => `data-k="${i}" data-j="${j}"`,
    ) || `<div class="empty">No ${kind.toLowerCase()}s in scope.</div>`)).join("");
    el.querySelectorAll("tr[data-k]").forEach((tr) => {
      const [kind, res] = kinds[Number(tr.dataset.k)];
      const r = lists[Number(tr.dataset.k)][Number(tr.dataset.j)];
      const want = Number((r.info.match(/\/(\d+)/) || [0, 0])[1]);
      tr.querySelectorAll("button[data-a]").forEach((b) => b.addEventListener("click", async () => {
        const base = `/api/workloads/${res}/${enc(r.namespace)}/${enc(r.name)}`;
        try {
          if (b.dataset.a === "open") return openResource({ ...KIND_GVR[kind], kind }, r);
          if (b.dataset.a === "logs") return openWorkloadLogs(kind, res, r);
          if (b.dataset.a === "restart") { if (!armed(b, "Confirm restart")) return; await api(`${base}/restart`, { method: "POST" }); toast(`Rolling restart of ${r.name} started`); }
          if (b.dataset.a === "up" || b.dataset.a === "down") {
            const n = Math.max(0, want + (b.dataset.a === "up" ? 1 : -1));
            if (n === 0 && !armed(b, "Scale to 0?")) return;
            await api(`${base}/scale`, { json: { replicas: n } });
            toast(`${r.name} scaled to ${n}`);
          }
          renderWorkloads();
        } catch (e) { toast(e.message, true); }
      }));
    });
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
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
      age(s.created),
    ]);
    const generic = (rows) => table(["Namespace", "Name", "Ready", "Age"], rows.map((r) => [
      esc(r.namespace), esc(r.name), r.ready ? badge(r.ready === "True" ? "Ready" : (r.reason || r.ready), r.ready === "True" ? "ok" : "warn") : "", age(r.created),
    ])) || `<div class="empty">None.</div>`;

    el.innerHTML = `
      ${(v.errors || []).map(errorBox).join("")}
      <div class="toolbar"><button type="button" class="primary" id="newSandbox" ${actAttr()}>＋ New sandbox</button>
        <span class="muted">Agent Sandbox API ${esc(v.api.coreVersion)}${v.api.extensionsVersion ? ` · extensions ${esc(v.api.extensionsVersion)}` : ""}. Click a sandbox to shell into or talk to its pod.</span></div>
      <h3>Sandboxes</h3>
      ${table(["Namespace", "Name", "Ready", "Isolation", "Pod", "Replicas", "Age"], sbRows, (i) => `class="clickable" data-i="${i}"`) || `<div class="empty">No sandboxes in scope. Create one with ＋ New sandbox.</div>`}
      <h3>Claims</h3>${generic(v.claims)}
      <h3>Templates</h3>${generic(v.templates)}
      <h3>Warm pools</h3>${generic(v.warmPools)}`;
    el.querySelectorAll("tr[data-i]").forEach((tr) => {
      const s = v.sandboxes[Number(tr.dataset.i)];
      tr.addEventListener("click", () => (s.pod ? openPod(s.pod)
        : openResource({ group: "agents.x-k8s.io", version: v.api.coreVersion, resource: "sandboxes", namespaced: true, kind: "Sandbox" }, s)));
    });
    $("newSandbox").addEventListener("click", () => { setTab("create"); loadTemplate("sandbox"); });
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

// ---------- AI inventory (AI-BOM) ----------
const AIBOM_CATS = [
  ["agent", "Agent sandboxes"], ["model-server", "Model servers"], ["mcp-server", "MCP servers"],
  ["llm-client", "Hosted LLM API clients"], ["gpu-workload", "Other GPU workloads"],
];
let aibomCat = "";

async function renderAIBOM() {
  const el = $("aibom");
  try {
    const inv = await api(`/api/aibom${qs()}`);
    const sum = inv.summary || {};
    const items = inv.items.filter((it) => !aibomCat || it.category === aibomCat);
    const catTitle = Object.fromEntries(AIBOM_CATS);
    const card = (key, label, value, sub) => `<div class="card clickable" data-cat="${esc(key)}"
      ${aibomCat === key ? `style="border-color:var(--accent)"` : ""}><div class="label">${esc(label)}</div>
      <div class="value">${esc(value)}</div><div class="sub">${esc(sub)}</div></div>`;
    const rows = items.map((it) => [
      badge(catTitle[it.category] || it.category, it.category === "agent" ? "ok" : it.category === "llm-client" ? "warn" : "info"),
      esc(it.namespace),
      `${esc(it.name)}${it.owner && it.owner !== `${it.kind}/${it.name}` ? `<div class="muted">${esc(it.owner)}</div>` : ""}`,
      `${esc(it.kind)}${it.replicas > 1 ? ` <span class="muted">×${esc(it.replicas)}</span>` : ""}`,
      `${esc(it.framework || "")}${it.model ? `<div class="muted">${esc(it.model)}</div>` : ""}`,
      (it.images || []).map((im) => `<div title="${esc(im.digest || "no digest reported")}">${esc(im.ref)}${im.digest ? ` <span class="muted">${esc(im.digest.slice(0, 19))}…</span>` : ""}</div>`).join(""),
      it.gpus ? esc(it.gpus) : `<span class="muted">-</span>`,
      it.isolation ? isolationBadge(it.isolation, false) : "",
      (it.providers || []).map((p) => badge(p, "warn")).join(" "),
      `<details><summary class="muted">${esc((it.evidence || []).length)} signal(s)</summary>${(it.evidence || []).map((e) => `<div>${esc(e)}</div>`).join("")}</details>`,
    ]);
    const dl = `/api/aibom${qs({ format: "cyclonedx" })}`;
    el.innerHTML = `
      ${(inv.errors || []).map(errorBox).join("")}
      <div class="toolbar"><button type="button" class="primary" id="aibomDownload">⤓ Download CycloneDX</button>
        <span class="muted">Every model, agent and MCP server in scope, with the evidence it was found by. LLM API keys are detected by name only; secret values are never read.</span></div>
      <div class="cards">
        ${AIBOM_CATS.map(([k, label]) => card(k, label, sum[k] || 0, aibomCat === k ? "click to show all" : "click to filter")).join("")}
        <div class="card"><div class="label">GPUs requested</div><div class="value">${esc(inv.gpus || 0)}</div>
          <div class="sub">${esc(inv.llmClients || 0)} workload(s) call hosted LLM APIs</div></div>
      </div>
      <h3>${esc(aibomCat ? catTitle[aibomCat] : "All AI components")} <span class="muted">(${items.length})</span></h3>
      ${table(["Category", "Namespace", "Name", "Kind", "Framework / model", "Images", "GPUs", "Isolation", "LLM APIs", "Detected by"], rows)
        || `<div class="empty">No AI components found${aibomCat ? " in this category" : " in scope"}.</div>`}`;
    el.querySelectorAll("[data-cat]").forEach((c) => c.addEventListener("click", () => {
      aibomCat = aibomCat === c.dataset.cat ? "" : c.dataset.cat;
      renderAIBOM();
    }));
    $("aibomDownload").addEventListener("click", () => { window.location.assign(dl); });
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

// ---------- Create / apply YAML ----------
function templates() {
  const ns = state.ns || "default";
  const sbv = state.config?.agentAPI?.coreVersion || "v1alpha1";
  return {
    deployment: { label: "Deployment + Service", yaml: `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
  namespace: ${ns}
  labels: { app: web }
spec:
  replicas: 2
  selector:
    matchLabels: { app: web }
  template:
    metadata:
      labels: { app: web }
    spec:
      containers:
        - name: web
          image: nginx:1.27-alpine
          ports:
            - containerPort: 80
          readinessProbe:
            httpGet: { path: /, port: 80 }
          resources:
            requests: { cpu: 50m, memory: 64Mi }
            limits: { memory: 128Mi }
---
apiVersion: v1
kind: Service
metadata:
  name: web
  namespace: ${ns}
spec:
  selector: { app: web }
  ports:
    - port: 80
      targetPort: 80
` },
    pod: { label: "Pod", yaml: `apiVersion: v1
kind: Pod
metadata:
  name: debug
  namespace: ${ns}
spec:
  containers:
    - name: debug
      image: busybox:1.37
      command: ["sh", "-c", "echo hello from KubeZilla; sleep 3600"]
` },
    sandbox: { label: "Agent Sandbox", yaml: `# An isolated environment for an AI agent (https://agent-sandbox.sigs.k8s.io).
# Uncomment runtimeClassName once gVisor or Kata is installed on your nodes.
apiVersion: agents.x-k8s.io/${sbv}
kind: Sandbox
metadata:
  name: my-agent
  namespace: ${ns}
spec:
  podTemplate:
    metadata:
      labels: { app: my-agent }
    spec:
      # runtimeClassName: gvisor
      automountServiceAccountToken: false
      containers:
        - name: agent
          image: python:3.12-slim
          command: ["sleep", "infinity"]
          resources:
            requests: { cpu: 100m, memory: 128Mi }
            limits: { memory: 512Mi }
` },
    job: { label: "Job", yaml: `apiVersion: batch/v1
kind: Job
metadata:
  name: hello
  namespace: ${ns}
spec:
  backoffLimit: 1
  template:
    spec:
      restartPolicy: Never
      containers:
        - name: hello
          image: busybox:1.37
          command: ["sh", "-c", "echo KubeZilla says hi; date"]
` },
    cronjob: { label: "CronJob", yaml: `apiVersion: batch/v1
kind: CronJob
metadata:
  name: nightly
  namespace: ${ns}
spec:
  schedule: "0 3 * * *"
  jobTemplate:
    spec:
      template:
        spec:
          restartPolicy: OnFailure
          containers:
            - name: task
              image: busybox:1.37
              command: ["sh", "-c", "echo nightly run"]
` },
    configmap: { label: "ConfigMap", yaml: `apiVersion: v1
kind: ConfigMap
metadata:
  name: app-config
  namespace: ${ns}
data:
  LOG_LEVEL: info
` },
    secret: { label: "Secret", yaml: `apiVersion: v1
kind: Secret
metadata:
  name: app-secret
  namespace: ${ns}
type: Opaque
stringData:          # plain text here; Kubernetes stores it base64-encoded
  API_TOKEN: change-me
` },
    namespace: { label: "Namespace", yaml: `apiVersion: v1
kind: Namespace
metadata:
  name: my-team
` },
    broken: { label: "🦖 Broken demo app", yaml: `# Listens on :3000, but the liveness probe checks :8080 → CrashLoopBackOff.
# Apply it, then open the pod and ask it "Why are you failing?"
apiVersion: apps/v1
kind: Deployment
metadata:
  name: checkout
  namespace: ${ns}
spec:
  replicas: 1
  selector:
    matchLabels: { app: checkout }
  template:
    metadata:
      labels: { app: checkout }
    spec:
      containers:
        - name: checkout
          image: hashicorp/http-echo:1.0
          args: ["-listen=:3000", "-text=checkout ok"]
          ports:
            - containerPort: 3000
          livenessProbe:
            httpGet: { path: /, port: 8080 }
            initialDelaySeconds: 5
            periodSeconds: 5
            failureThreshold: 2
` },
  };
}

function renderCreate() {
  const el = $("create");
  if (el.dataset.ready) return;
  el.dataset.ready = "1";
  const t = templates();
  el.innerHTML = `
    ${canAct() ? "" : `<div class="note">${readOnlyTitle}: you can dry-run, but not apply.</div>`}
    <div class="editor-wrap">
      <div>
        <textarea class="code" id="yamlIn" spellcheck="false" placeholder="Paste Kubernetes YAML (multiple documents separated by ---), or pick a template →"></textarea>
        <div class="toolbar" style="margin-top:10px">
          <button type="button" id="dry">Dry run</button>
          <button type="button" class="primary" id="apply" ${actAttr()}>Apply</button>
          <label>Default namespace <input type="text" id="applyNS" placeholder="default" value="${esc(state.ns)}" style="width:160px"></label>
        </div>
        <div id="applyResult"></div>
      </div>
      <div class="side-panel">
        <div class="panel"><h4>Templates</h4><div class="chips">${Object.entries(t).map(([k, v]) => `<button type="button" data-t="${k}">${esc(v.label)}</button>`).join("")}</div></div>
        <div class="panel"><h4>New namespace</h4><div class="toolbar" style="margin:0"><input type="text" id="newNS" placeholder="team-a" style="flex:1"><button type="button" id="createNS" ${actAttr()}>Create</button></div></div>
        <div class="panel muted" style="font-size:12.5px">Uses <strong>server-side apply</strong> (like <code>kubectl apply --server-side</code>) with your kubeconfig. Dry run validates against the API server and admission webhooks without saving. Every apply is in the audit log.</div>
      </div>
    </div>`;
  wireTabKey($("yamlIn"));
  el.querySelectorAll("[data-t]").forEach((b) => b.addEventListener("click", () => loadTemplate(b.dataset.t)));
  $("dry").addEventListener("click", () => applyYAML($("yamlIn").value, true, $("applyResult"), $("applyNS").value));
  $("apply").addEventListener("click", () => applyYAML($("yamlIn").value, false, $("applyResult"), $("applyNS").value));
  $("createNS").addEventListener("click", async () => {
    const name = $("newNS").value.trim();
    if (!name) return;
    try {
      await api("/api/namespaces", { json: { name } });
      toast(`Namespace ${name} created`);
      $("ns").insertAdjacentHTML("beforeend", `<option>${esc(name)}</option>`);
      $("newNS").value = "";
    } catch (e) { toast(e.message, true); }
  });
}

function loadTemplate(key) {
  renderCreate();
  const t = templates()[key];
  if (t) { $("yamlIn").value = t.yaml; $("applyResult").innerHTML = ""; $("yamlIn").focus(); }
}

function wireTabKey(ta) {
  ta.addEventListener("keydown", (e) => {
    if (e.key !== "Tab") return;
    e.preventDefault();
    const s = ta.selectionStart;
    ta.setRangeText("  ", s, ta.selectionEnd, "end");
  });
}

async function applyYAML(yaml, dryRun, out, namespace) {
  out.innerHTML = `<p class="muted">${dryRun ? "Validating…" : "Applying…"}</p>`;
  try {
    const r = await api("/api/apply", { json: { yaml, dryRun, namespace } });
    const ok = r.results.every((x) => x.result !== "error");
    out.innerHTML = `<div class="${ok ? "note" : "error"}">${dryRun ? "Dry run (nothing saved)" : "Applied"} — ${r.results.length} object(s)</div>`
      + table(["Kind", "Name", "Result"], r.results.map((x) => [esc(x.kind), esc(x.namespace ? x.namespace + "/" : "") + esc(x.name),
        x.result === "error" ? `${badge("error", "bad")} <span class="muted">${esc(x.error)}</span>` : badge(dryRun ? `would be ${x.result}` : x.result, "ok")]));
    if (!dryRun && ok) toast("Applied ✓");
  } catch (e) {
    out.innerHTML = errorBox(e);
  }
}

// ---------- Events ----------
function eventTable(evs) {
  return table(["Age", "Type", "Reason", "Object", "Message"], evs.map((e) => [
    age(e.time), badge(e.type, e.type === "Warning" ? "warn" : "info"), esc(e.reason),
    `<span class="muted">${esc(e.namespace)}/</span>${esc(e.object)}`, esc(e.message) + (e.count > 1 ? ` <span class="muted">×${e.count}</span>` : ""),
  ]));
}

async function renderEvents() {
  try {
    const evs = await api(`/api/events${qs()}`);
    const q = $("eventFilter").value.trim().toLowerCase();
    const shown = evs.filter((e) => (!$("eventWarn").checked || e.type === "Warning")
      && (!q || [e.reason, e.object, e.message, e.namespace].some((v) => (v || "").toLowerCase().includes(q))));
    $("eventTable").innerHTML = eventTable(shown) || `<div class="empty">No events in scope.</div>`;
  } catch (e) {
    $("eventTable").innerHTML = errorBox(e);
  }
}

// ---------- Findings ----------
async function renderFindings() {
  try {
    const r = await api(`/api/findings${qs()}`);
    const sev = { critical: "bad", warning: "warn", info: "info" };
    const fixable = (f) => (f.resource.kind === "Pod" || f.resource.kind === "Deployment") && f.resource.namespace;
    $("findingTable").innerHTML = (r.error ? errorBox(r.error) : "") + (table(
      ["Severity", "Reason", "Resource", "Message", ""],
      r.findings.map((f, i) => [
        badge(f.severity, sev[f.severity] || "info"), esc(f.reason),
        `${esc(f.resource.kind)} <span class="muted">${esc(f.resource.namespace ? f.resource.namespace + "/" : "")}</span>${esc(f.resource.name)}`,
        esc(f.message),
        fixable(f) ? `<button type="button" class="small fix" data-fix="${i}">🛠 Fix it</button>` : "",
      ]),
      (i) => (r.findings[i].resource.kind === "Pod" ? `class="clickable" data-i="${i}"` : ""),
    ) || `<div class="empty">✅ No problems detected in scope.</div>`);
    $("findingTable").querySelectorAll("button[data-fix]").forEach((b) => b.addEventListener("click", (e) => {
      e.stopPropagation();
      const f = r.findings[Number(b.dataset.fix)];
      openFix({ kind: f.resource.kind, namespace: f.resource.namespace, name: f.resource.name });
    }));
    $("findingTable").querySelectorAll("tr[data-i]").forEach((tr) => tr.addEventListener("click", async () => {
      const f = r.findings[Number(tr.dataset.i)];
      const pods = await api(`/api/pods?namespace=${enc(f.resource.namespace)}`);
      const p = pods.find((x) => x.name === f.resource.name);
      if (p) openPod(p, "chat");
    }));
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
    btn.textContent = "✧ Diagnose with AI";
  }
}

// ---------- Audit ----------
async function renderAudit() {
  const el = $("audit");
  try {
    const entries = await api("/api/audit");
    const note = canAct()
      ? `Manage mode: changes act with your kubeconfig. Each one is listed here and printed to the <code>kz dashboard</code> log.`
      : `Read-only mode (started with <code>--read-only</code>).`;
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

// ---------- Settings (bring your own model) ----------
async function loadLLM() {
  try {
    state.llm = await api("/api/llm/settings");
  } catch (_) { state.llm = { configured: false }; }
  const l = state.llm;
  $("modelBadge").innerHTML = l.source === "dashboard"
    ? `✧ ${esc(l.model)}<br><span>${esc((state.presets.find((p) => p.id === l.preset) || {}).label || l.provider)}</span>`
    : l.configured ? `✧ ${esc(l.name)} <span>(from environment)</span>` : `✧ No model — <u>set one up</u>`;
}

async function renderSettings() {
  const el = $("settings");
  if (!state.presets.length) state.presets = await api("/api/llm/presets");
  await loadLLM();
  const cur = state.llm;
  let sel = state.presets.find((p) => p.id === cur.preset) || state.presets[0];
  const draw = () => {
    const isCur = cur.source === "dashboard" && cur.preset === sel.id;
    el.innerHTML = `
      <div class="note">${cur.source === "dashboard"
        ? `Active model: <strong>${esc(cur.model)}</strong> via ${esc(sel.label && cur.preset === sel.id ? sel.label : cur.provider)}${cur.baseURL ? ` at <code>${esc(cur.baseURL)}</code>` : ""}${cur.hasKey ? ` · key ${esc(cur.keyHint)}` : ""}`
        : cur.configured ? `Using <strong>${esc(cur.name)}</strong> from the environment (<code>--model</code>, <code>ANTHROPIC_API_KEY</code>, …). Pick a preset below to override it.`
        : `No model configured. Pick one below — hosted with your key, or a local runner with no key at all.`}</div>
      <h3>Choose a provider</h3>
      <div class="presets">${state.presets.map((p) => `<button type="button" class="preset ${p.id === sel.id ? "active" : ""}" data-p="${p.id}">
        <strong>${esc(p.label)}</strong><span class="tag">${p.local ? "Local · no key needed" : "Hosted · needs a key"}</span></button>`).join("")}</div>
      <h3>${esc(sel.label)}</h3>
      <div class="form">
        <label for="sBase">Endpoint</label><input type="text" id="sBase" value="${esc(isCur ? cur.baseURL : sel.baseURL)}">
        <label for="sModel">Model</label>
        <div class="toolbar" style="margin:0"><input type="text" id="sModel" list="modelList" value="${esc(isCur ? cur.model : sel.model)}" placeholder="model id" style="flex:1">
          <datalist id="modelList"></datalist><button type="button" id="sList">List models</button></div>
        <label for="sKey">API key</label>
        <input type="password" id="sKey" autocomplete="off" placeholder="${esc(isCur && cur.hasKey ? `saved (${cur.keyHint}) — leave blank to keep` : sel.needsKey ? sel.keyHint || "required" : "optional for local runners")}">
        <span></span><label class="toggle"><input type="checkbox" id="sRemember" ${cur.remember ? "checked" : ""}> Remember on this machine (saved to a 0600 file in your user config dir)</label>
        <span></span><div class="toolbar" style="margin:0">
          <button type="button" class="primary" id="sSave">Save &amp; use</button>
          <button type="button" id="sTest">Test connection</button>
          ${cur.source === "dashboard" ? `<button type="button" class="ghost" id="sReset">Reset to environment</button>` : ""}
          ${sel.docs ? `<a href="${esc(sel.docs)}" target="_blank" rel="noopener noreferrer">Docs ↗</a>` : ""}
        </div>
      </div>
      <div id="sResult" style="margin-top:14px"></div>
      ${sel.id === "docker-model-runner" ? `<p class="muted">Enable host TCP access: <code>docker desktop enable model-runner --tcp 12434</code>, then <code>docker model pull ai/llama3.2</code>. Newer versions also serve <code>http://localhost:12434/v1</code>.</p>` : ""}
      ${sel.id === "ollama" ? `<p class="muted">Start with <code>ollama serve</code> and <code>ollama pull llama3.2</code>.</p>` : ""}
      ${sel.id === "huggingface" ? `<p class="muted">Use a token with “Make calls to Inference Providers” permission. Append <code>:provider</code> to a model id to pin a provider.</p>` : ""}
      <h3>Dashboard</h3>
      <dl class="kv"><dt>Mode</dt><dd>${canAct() ? badge("manage", "warn") + " changes act with your kubeconfig and are audited" : badge("read-only", "ok")}</dd>
        <dt>Version</dt><dd>kz ${esc(state.config?.version)}</dd><dt>API server</dt><dd><code>${esc(state.config?.server)}</code></dd></dl>`;
    el.querySelectorAll("[data-p]").forEach((b) => b.addEventListener("click", () => { sel = state.presets.find((p) => p.id === b.dataset.p); draw(); }));
    const form = () => ({ preset: sel.id, provider: sel.provider, baseURL: $("sBase").value.trim(), model: $("sModel").value.trim(), apiKey: $("sKey").value.trim(), remember: $("sRemember").checked });
    const out = (html) => { $("sResult").innerHTML = html; };
    $("sList").addEventListener("click", async () => {
      out(`<p class="muted">Asking ${esc($("sBase").value)} for its models…</p>`);
      try {
        const f = form();
        const ms = await api("/api/llm/models", { json: { provider: f.provider, baseURL: f.baseURL, apiKey: f.apiKey } });
        $("modelList").innerHTML = ms.map((m) => `<option value="${esc(m)}">`).join("");
        out(`<div class="note">${ms.length} model(s) available — click the Model field to pick one.</div>`);
      } catch (e) { out(errorBox(e)); }
    });
    $("sSave").addEventListener("click", async () => {
      try {
        Object.assign(cur, await api("/api/llm/settings", { json: form() }));
        await loadLLM();
        Object.assign(cur, state.llm);
        toast(`Using ${cur.model}`);
        draw();
      } catch (e) { out(errorBox(e)); }
    });
    $("sTest").addEventListener("click", async () => {
      out(`<p class="muted">Testing the saved model…</p>`);
      try {
        const r = await api("/api/llm/test", { method: "POST" });
        out(`<div class="note">✅ ${esc(r.provider)} / ${esc(r.model || "")} replied in ${(r.latencyMs / 1000).toFixed(1)}s: “${esc(r.reply)}”</div>`);
      } catch (e) { out(errorBox(e)); }
    });
    $("sReset")?.addEventListener("click", async () => {
      await api("/api/llm/settings", { json: { reset: true } });
      await loadLLM();
      Object.assign(cur, { source: "environment", preset: "", ...state.llm });
      draw();
    });
  };
  draw();
}

// ---------- shell ----------
const views = {
  overview: { title: "Overview", render: renderOverview, live: true },
  topology: { title: "Topology", render: renderTopology, live: true },
  events: { title: "Events", render: renderEvents, live: true },
  pods: { title: "Pods", render: renderPods, live: true },
  workloads: { title: "Deployments & sets", render: renderWorkloads, live: true },
  agents: { title: "AI agents (Agent Sandbox)", render: renderAgents, live: true },
  aibom: { title: "AI inventory (AI-BOM)", render: renderAIBOM },
  resources: { title: "All resources", render: renderResources, live: true },
  create: { title: "Create / apply YAML", render: renderCreate },
  findings: { title: "Findings & AI diagnosis", render: renderFindings },
  assistant: { title: "Ask the cluster", render: renderAssistant },
  audit: { title: "Audit log", render: renderAudit, live: true },
  forwards: { title: "Port forwards", render: renderForwards, live: true },
  settings: { title: "Model & settings", render: renderSettings },
};

function refresh() { return views[state.tab].render(); }

function setTab(tab) {
  state.tab = tab;
  document.querySelectorAll("#nav button").forEach((b) => b.classList.toggle("active", b.dataset.tab === tab));
  document.querySelectorAll(".view").forEach((v) => v.classList.toggle("active", v.id === tab));
  $("viewTitle").textContent = views[tab].title;
  history.replaceState(null, "", `#${tab}`);
  refresh();
}

function schedule() {
  clearInterval(state.timer);
  // Only cheap, read-only views refresh live; nothing that costs model tokens.
  if ($("auto").checked) {
    state.timer = setInterval(() => {
      const v = views[state.tab];
      const typing = ["INPUT", "TEXTAREA", "SELECT"].includes(document.activeElement?.tagName) && document.activeElement.closest("main");
      if (v.live && !typing && document.visibilityState === "visible") v.render();
    }, state.tab === "topology" ? 10000 : 5000);
  }
}

async function init() {
  try {
    state.config = await api("/api/config");
    const c = state.config;
    $("cluster").innerHTML = `${esc(c.server || "in-cluster")} · ${esc(c.kubernetesVersion || "")} · kz ${esc(c.version)}
      · ${c.enableActions ? badge("manage mode", "warn") : badge("read-only", "ok")}`;
  } catch (e) {
    $("cluster").textContent = `Cannot reach cluster: ${e.message}`;
  }
  try {
    const nss = await api("/api/namespaces");
    $("ns").insertAdjacentHTML("beforeend", nss.map((n) => `<option>${esc(n)}</option>`).join(""));
  } catch (_) { /* namespace list is optional (RBAC may forbid it) */ }
  api("/api/llm/presets").then((p) => { state.presets = p; loadLLM(); }).catch(() => {});

  document.querySelectorAll("#nav button").forEach((b) => b.addEventListener("click", () => setTab(b.dataset.tab)));
  $("ns").addEventListener("change", () => {
    state.ns = $("ns").value;
    $("create").dataset.ready = "";
    $("assistant").dataset.ready = "";
    refresh();
  });
  $("refresh").addEventListener("click", refresh);
  $("auto").addEventListener("change", schedule);
  $("quickCreate").addEventListener("click", () => setTab("create"));
  $("modelBadge").addEventListener("click", () => setTab("settings"));
  $("podFilter").addEventListener("input", drawPods);
  $("podProblems").addEventListener("change", drawPods);
  $("podAgents").addEventListener("change", drawPods);
  $("eventFilter").addEventListener("input", renderEvents);
  $("eventWarn").addEventListener("change", renderEvents);
  $("kindSelect").addEventListener("change", renderResources);
  $("resFilter").addEventListener("input", renderResources);
  $("diagnose").addEventListener("click", diagnose);
  $("drawerClose").addEventListener("click", () => closeDrawer());
  document.addEventListener("keydown", (e) => { if (e.key === "Escape" && !document.activeElement?.closest(".xterm")) closeDrawer(); });

  window.addEventListener("hashchange", () => { const t = location.hash.slice(1); if (views[t] && t !== state.tab) setTab(t); });
  const start = location.hash.slice(1);
  setTab(views[start] ? start : "overview");
  schedule();
  document.querySelectorAll("#nav button").forEach((b) => b.addEventListener("click", schedule));
}

// Start once every script has loaded, so views registered by clusters.js,
// studio.js and others exist.
document.addEventListener("DOMContentLoaded", init);

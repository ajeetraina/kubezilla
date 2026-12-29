// KubeZilla dashboard — Sandbox Studio, Governance and the audit trail.
// Loaded after app.js; registers its views in the shared `views` table.
"use strict";

const studio = { meta: null, backend: "cluster", template: "python", last: null };

// ---------- shared terminal (pod or Docker Sandbox) ----------
function termInto(el, wsPath) {
  el.innerHTML = "";
  const term = new window.Terminal({ cursorBlink: true, fontSize: 13,
    fontFamily: "ui-monospace, SFMono-Regular, Menlo, monospace", theme: { background: "#07090c" } });
  const fit = new window.FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open(el);
  fit.fit();
  const proto = location.protocol === "https:" ? "wss" : "ws";
  const ws = new WebSocket(`${proto}://${location.host}${wsPath}`);
  ws.binaryType = "arraybuffer";
  const sendSize = () => { if (ws.readyState === 1) ws.send(JSON.stringify({ type: "resize", cols: term.cols, rows: term.rows })); };
  ws.onopen = () => { sendSize(); term.focus(); };
  ws.onmessage = (e) => term.write(typeof e.data === "string" ? e.data : new Uint8Array(e.data));
  ws.onclose = (e) => term.write(`\r\n\x1b[90m[session closed${e.reason ? ": " + e.reason : ""}]\x1b[0m\r\n`);
  term.onData((d) => { if (ws.readyState === 1) ws.send(JSON.stringify({ type: "stdin", data: d })); });
  const ro = new ResizeObserver(() => { try { fit.fit(); sendSize(); } catch (_) { /* closing */ } });
  ro.observe(el);
  return () => { ws.onclose = null; ws.close(); ro.disconnect(); term.dispose(); };
}

function untilText(ts) {
  if (!ts) return "";
  const s = (new Date(ts).getTime() - Date.now()) / 1000;
  if (s <= 0) return "expiring";
  const mins = Math.ceil(s / 60);
  if (mins < 60) return `${mins}m left`;
  return `${Math.floor(mins / 60)}h ${mins % 60}m left`;
}
const money = (v, cur = "USD") => (v < 0.01 && v > 0 ? "<0.01" : v.toFixed(2)) + " " + cur;
const NET = { none: ["no network", "ok"], web: ["internet only", "warn"], open: ["open network", "bad"] };
const baseName = (p) => String(p || "").split(/[\\/]/).pop();
const netBadge = (n) => (n ? badge(...(NET[n] || [n, "done"])) : `<span class="muted">—</span>`);

// ---------- Sandboxes view ----------
async function renderSandboxes() {
  const el = $("sandboxes");
  if (!el.dataset.ready) {
    try {
      studio.meta = await api("/api/studio");
    } catch (e) {
      el.innerHTML = errorBox(e);
      return;
    }
    el.dataset.ready = "1";
    el.innerHTML = studioShell(studio.meta);
    wireStudio(el);
  }
  const nsBox = $("sbNs");
  if (nsBox && document.activeElement !== nsBox && state.ns && !nsBox.dataset.touched) nsBox.value = state.ns;
  await Promise.all([drawClusterSandboxes(), drawDockerSandboxes()]);
}

function studioShell(m) {
  const iso = m.isolation;
  const d = m.docker;
  return `
  <div class="cards">
    <div class="card"><div class="label">Cluster isolation</div><div class="value sm">${esc(iso.kind)}</div>
      <div class="sub">${esc(iso.message)}</div></div>
    <div class="card"><div class="label">This machine</div><div class="value sm">${d.available ? "microVM" : "—"}</div>
      <div class="sub">${d.available ? `Docker Sandboxes ${esc(d.version || "")}: each sandbox gets its own kernel and Docker daemon.` : esc(d.reason || "")}</div></div>
    <div class="card"><div class="label">Policy</div><div class="value sm">${esc(state.config?.policy || "default")}</div>
      <div class="sub">TTL ≤ ${esc(m.rules.maxTTL)}, CPU ≤ ${esc(m.rules.maxCPU)}, memory ≤ ${esc(m.rules.maxMemory)}${(m.rules.allowedImages || []).length ? `, images from ${esc(m.rules.allowedImages.join(", "))}` : ""}. <a href="#governance">Details</a></div></div>
    <div class="card"><div class="label">Est. cost now</div><div class="value sm" id="costNow">—</div>
      <div class="sub" id="costSub">Cluster sandboxes, from requested CPU and memory.</div></div>
  </div>

  <div class="seg" id="backendSeg">
    <button type="button" data-b="cluster" class="active">☸ Cluster · Agent Sandbox</button>
    <button type="button" data-b="docker">🖥 This machine · Docker Sandboxes</button>
  </div>

  <div id="clusterForm" class="panel">
    ${m.agentAPI.installed ? "" : `<div class="note">${esc(m.installHint)}</div>`}
    <div class="tiles" id="tplTiles">${m.templates.map((t) => `
      <button type="button" class="tile${t.id === studio.template ? " active" : ""}" data-t="${esc(t.id)}">
        <strong>${esc(t.title)}</strong><span class="muted">${esc(t.image || "your image")}</span><small>${esc(t.description)}</small></button>`).join("")}
    </div>
    <div class="form">
      <label for="sbName">Name</label><input type="text" id="sbName" placeholder="generated if empty">
      <label for="sbNs">Namespace</label><input type="text" id="sbNs" value="${esc(state.ns || "default")}">
      <label for="sbImage">Image</label><input type="text" id="sbImage" placeholder="from the template">
      <label for="sbCPU">CPU / memory</label><div class="grid-2"><input type="text" id="sbCPU" placeholder="cpu, e.g. 1"><input type="text" id="sbMem" placeholder="memory, e.g. 1Gi"></div>
      <label for="sbTTL">Expires after</label><div><input type="number" id="sbTTL" min="5" max="${m.maxTTL}" step="5" value="${m.defaultTTL}"> <span class="muted">minutes (policy maximum ${m.maxTTL})</span></div>
      <label>Network</label><div class="radios">${m.networkModes.map((n) => `
        <label><input type="radio" name="sbNet" value="${esc(n)}" ${n === m.rules.defaultNetwork ? "checked" : ""}> ${netBadge(n)}</label>`).join("")}</div>
    </div>
    <div class="toolbar" style="margin-top:14px">
      <button type="button" id="sbPreview">Preview YAML &amp; policy</button>
      <button type="button" class="primary" id="sbCreate" ${m.canCreate ? "" : `disabled title="Sandbox creation is off (read-only or denied by policy)"`}>Create sandbox</button>
      <button type="button" id="sbSaveTpl" ${m.agentAPI.extensionsVersion && m.canCreate ? "" : `disabled title="Needs the Agent Sandbox extensions"`}>Save as template</button>
      <span class="muted">Non-root, no ServiceAccount token, all capabilities dropped, read-only root filesystem, default-deny network, auto-delete on expiry.</span>
    </div>
    <div id="sbOut"></div>
  </div>

  <div id="dockerForm" class="panel" hidden>
    ${d.available ? "" : `<div class="note">${esc(d.reason)}</div>`}
    <div class="form">
      <label for="dxAgent">Agent</label><select id="dxAgent">${["shell", "claude", "codex", "copilot", "gemini", "docker-agent", "opencode", "kiro", "cursor"].map((a) => `<option>${a}</option>`).join("")}</select>
      <label for="dxName">Name</label><input type="text" id="dxName" placeholder="generated if empty">
      <label for="dxCPU">CPUs / memory</label><div class="grid-2"><input type="number" id="dxCPU" min="0" max="16" placeholder="auto"><input type="text" id="dxMem" placeholder="e.g. 2g"></div>
      <label for="dxImage">Image</label><input type="text" id="dxImage" placeholder="the agent's hardened default image">
      <label for="dxDeny">Block hosts</label><input type="text" id="dxDeny" placeholder="comma-separated, e.g. example.com">
    </div>
    <div class="toolbar" style="margin-top:14px">
      <button type="button" class="primary" id="dxCreate" ${d.available && m.canCreate ? "" : "disabled"}>Create microVM sandbox</button>
      <span class="muted">No host folder is mounted: the agent works inside the microVM only. Network rules come from <code>sbx policy</code>.</span>
    </div>
    <div id="dxOut"></div>
  </div>

  <h3>Cluster sandboxes</h3><div id="clusterList"></div>
  <h3>Templates &amp; warm pools</h3><div id="poolList"></div>
  <h3>Docker Sandboxes on this machine</h3><div id="dockerList"></div>`;
}

function studioRequest(dryRun) {
  const v = (id) => $(id).value.trim();
  return {
    template: studio.template, name: v("sbName"), namespace: v("sbNs"), image: v("sbImage"),
    cpu: v("sbCPU"), memory: v("sbMem"), ttlMinutes: Number($("sbTTL").value) || 0,
    network: (document.querySelector("input[name=sbNet]:checked") || {}).value || "", dryRun,
  };
}

function decisionBox(d) {
  return d.allowed
    ? `<div class="note ok">✅ Allowed by policy.</div>`
    : `<div class="error">⛔ Denied by policy rule <code>${esc(d.rule)}</code>: ${esc(d.reason)}</div>`;
}

function wireStudio(el) {
  el.querySelectorAll("#backendSeg button").forEach((b) => b.addEventListener("click", () => {
    studio.backend = b.dataset.b;
    el.querySelectorAll("#backendSeg button").forEach((x) => x.classList.toggle("active", x === b));
    $("clusterForm").hidden = studio.backend !== "cluster";
    $("dockerForm").hidden = studio.backend !== "docker";
  }));
  el.querySelectorAll("#tplTiles .tile").forEach((t) => t.addEventListener("click", () => {
    studio.template = t.dataset.t;
    el.querySelectorAll("#tplTiles .tile").forEach((x) => x.classList.toggle("active", x === t));
    const tpl = studio.meta.templates.find((x) => x.id === studio.template);
    $("sbImage").placeholder = tpl.image || "registry/image:tag";
    $("sbCPU").placeholder = `cpu, default ${tpl.cpu}`;
    $("sbMem").placeholder = `memory, default ${tpl.memory}`;
  }));
  $("sbNs").addEventListener("input", () => { $("sbNs").dataset.touched = "1"; });
  $("sbPreview").addEventListener("click", async () => {
    const out = $("sbOut");
    try {
      const r = await api("/api/studio/sandboxes", { json: studioRequest(true) });
      out.innerHTML = decisionBox(r.decision) + `<pre class="patch">${esc(r.yaml)}</pre>`;
    } catch (e) { out.innerHTML = errorBox(e); }
  });
  $("sbCreate").addEventListener("click", async (ev) => {
    const out = $("sbOut");
    ev.target.disabled = true;
    try {
      const r = await api("/api/studio/sandboxes", { json: studioRequest(false) });
      out.innerHTML = `<div class="note ok">✅ Sandbox <strong>${esc(r.namespace)}/${esc(r.name)}</strong> created with ${esc(r.isolation.kind)} isolation and ${esc(NET[r.request.network]?.[0] || r.request.network)}. It deletes itself in ${esc(r.request.ttlMinutes)} minutes. Open a shell from the list below once it is Ready.</div>`;
      toast(`Sandbox ${r.name} created`);
      $("sbName").value = "";
      drawClusterSandboxes();
    } catch (e) { out.innerHTML = errorBox(e); } finally { ev.target.disabled = !studio.meta.canCreate; }
  });
  $("sbSaveTpl").addEventListener("click", async () => {
    const out = $("sbOut");
    const req = studioRequest(false);
    if (!req.name) req.name = `${studio.template}-template`;
    try {
      const r = await api("/api/studio/templates", { json: req });
      out.innerHTML = `<div class="note ok">Saved SandboxTemplate <strong>${esc(r.namespace)}/${esc(r.name)}</strong>. Start a warm pool from it below.</div>`;
      drawClusterSandboxes();
    } catch (e) { out.innerHTML = errorBox(e); }
  });
  $("dxCreate").addEventListener("click", async (ev) => {
    const out = $("dxOut");
    ev.target.disabled = true;
    out.innerHTML = `<div class="note">Starting a microVM… the first one can take a minute while the image is pulled.</div>`;
    try {
      const r = await api("/api/sbx/sandboxes", { json: {
        agent: $("dxAgent").value, name: $("dxName").value.trim(), cpus: Number($("dxCPU").value) || 0,
        memory: $("dxMem").value.trim(), image: $("dxImage").value.trim(), denyHost: $("dxDeny").value.trim() } });
      out.innerHTML = `<div class="note ok">✅ Docker Sandbox <strong>${esc(r.name)}</strong> is running. Open a shell from the list below.</div>`;
      $("dxName").value = "";
      drawDockerSandboxes();
    } catch (e) { out.innerHTML = errorBox(e); } finally { ev.target.disabled = false; }
  });
}

async function drawClusterSandboxes() {
  const list = $("clusterList"), pools = $("poolList");
  if (!list) return;
  try {
    const [v, u] = await Promise.all([api(`/api/agents${qs()}`), api(`/api/studio/usage${qs()}`)]);
    if (!v.api.installed) {
      list.innerHTML = `<div class="empty">${esc(studio.meta.installHint)}</div>`;
      pools.innerHTML = "";
      return;
    }
    const cost = {};
    u.sandboxes.forEach((r) => { cost[`${r.namespace}/${r.name}`] = r; });
    const total = u.sandboxes.reduce((a, r) => a + r.costPerHour, 0);
    const idle = u.sandboxes.filter((r) => r.idle).length;
    if ($("costNow")) {
      $("costNow").textContent = `${money(total, u.rates.currency)}/h`;
      $("costSub").textContent = `${u.sandboxes.length} sandbox(es)${idle ? `, ${idle} idle` : ""}. ${u.metrics ? "Usage from metrics-server." : "Install metrics-server to detect idle sandboxes."}`;
    }
    const rows = v.sandboxes.map((s) => {
      const c = cost[`${s.namespace}/${s.name}`];
      const suspended = s.mode === "Suspended";
      const status = suspended ? badge("suspended", "done")
        : badge(s.ready === "True" ? "Ready" : (s.reason || s.ready), s.ready === "True" ? "ok" : s.ready === "False" ? "bad" : "warn");
      return [
        `<strong>${esc(s.name)}</strong><div class="muted">${esc(s.namespace)}${s.template ? " · " + esc(s.template) : ""}</div>${(s.warnings || []).map((w) => `<div class="warnline">⚠ ${esc(w)}</div>`).join("")}`,
        status + (c && c.idle ? " " + badge("idle", "warn") : ""),
        isolationBadge(s.isolation, s.privileged),
        netBadge(s.network),
        s.expires ? `<span title="${esc(new Date(s.expires).toLocaleString())}">${esc(untilText(s.expires))}</span>` : `<span class="muted">never</span>`,
        c ? `${money(c.costPerHour, u.rates.currency)}/h<div class="muted">${money(c.costSoFar, u.rates.currency)} so far</div>` : "",
        `<div class="btns">
          <button type="button" data-op="shell" ${s.pod && !suspended ? "" : "disabled"} ${actAttr()}>Shell</button>
          <button type="button" data-op="${suspended ? "resume" : "suspend"}" ${actAttr()}>${suspended ? "Resume" : "Suspend"}</button>
          <button type="button" data-op="extend" ${actAttr()} title="Add 30 minutes, up to the policy maximum">+30m</button>
          <button type="button" data-op="delete" class="danger" ${actAttr()}>Delete</button></div>`,
      ];
    });
    list.innerHTML = table(["Sandbox", "Status", "Isolation", "Network", "Expires", "Cost", ""], rows, (i) => `data-i="${i}"`)
      || `<div class="empty">No sandboxes in scope yet. Create one above.</div>`;
    list.querySelectorAll("tr[data-i]").forEach((tr) => {
      const s = v.sandboxes[Number(tr.dataset.i)];
      tr.querySelectorAll("button[data-op]").forEach((b) => b.addEventListener("click", async () => {
        const op = b.dataset.op;
        if (op === "shell") { openPod(s.pod, "terminal"); return; }
        if (op === "delete" && !armed(b)) return;
        try {
          await api(`/api/studio/sandboxes/${enc(s.namespace)}/${enc(s.name)}/${op}${op === "extend" ? "?minutes=30" : ""}`, { method: "POST" });
          toast(`${s.name}: ${op} done`);
          drawClusterSandboxes();
        } catch (e) { toast(e.message, true); }
      }));
    });

    // Templates & warm pools.
    if (!v.api.extensionsVersion) {
      pools.innerHTML = `<div class="empty">Templates, warm pools and claims need the Agent Sandbox extensions. Install: <code>kubectl apply -f https://github.com/kubernetes-sigs/agent-sandbox/releases/latest/download/sandbox-with-extensions.yaml</code></div>`;
      return;
    }
    const poolOf = {};
    v.warmPools.forEach((p) => { poolOf[`${p.namespace}/${p.name}`] = p; });
    pools.innerHTML = (table(["Template", "Warm pool", ""], v.templates.map((t) => {
      const pool = poolOf[`${t.namespace}/${t.name}-pool`];
      return [
        `<strong>${esc(t.name)}</strong><div class="muted">${esc(t.namespace)}</div>`,
        pool ? badge(pool.ready === "True" ? "ready" : (pool.reason || "warming"), pool.ready === "True" ? "ok" : "warn") + ` ${esc(pool.name)}` : `<span class="muted">none</span>`,
        `<div class="btns"><input type="number" min="0" max="20" value="2" class="mini" data-rep> <button type="button" data-op="pool" ${actAttr()}>${pool ? "Resize pool" : "Start warm pool"}</button>
          <button type="button" data-op="claim" class="primary" ${pool ? "" : "disabled"} ${actAttr()}>Claim one</button></div>`,
      ];
    }), (i) => `data-t="${i}"`) || `<div class="empty">No templates yet. Fill in the form and choose “Save as template”.</div>`) + `<div id="claimOut"></div>`;
    pools.querySelectorAll("tr[data-t]").forEach((tr) => {
      const t = v.templates[Number(tr.dataset.t)];
      tr.querySelector("[data-op=pool]").addEventListener("click", async () => {
        try {
          await api("/api/studio/warmpools", { json: { namespace: t.namespace, template: t.name, name: `${t.name}-pool`, replicas: Number(tr.querySelector("[data-rep]").value) } });
          toast(`Warm pool for ${t.name} updated`);
          drawClusterSandboxes();
        } catch (e) { toast(e.message, true); }
      });
      tr.querySelector("[data-op=claim]").addEventListener("click", async () => {
        const t0 = performance.now();
        try {
          const r = await api("/api/studio/claims", { json: { namespace: t.namespace, warmPool: `${t.name}-pool`, ttlMinutes: studio.meta.defaultTTL } });
          $("claimOut").innerHTML = `<div class="note ok">Claimed <strong>${esc(r.name)}</strong> in ${Math.round(performance.now() - t0)} ms. It appears in the list when the controller binds it.</div>`;
          drawClusterSandboxes();
        } catch (e) { $("claimOut").innerHTML = errorBox(e); }
      });
    });
  } catch (e) {
    list.innerHTML = errorBox(e);
  }
}

async function drawDockerSandboxes() {
  const el = $("dockerList");
  if (!el) return;
  try {
    const v = await api("/api/sbx");
    if (!v.status.available) {
      el.innerHTML = `<div class="empty">${esc(v.status.reason)}</div>`;
      return;
    }
    el.innerHTML = table(["Sandbox", "Agent", "Status", "Workspace", ""], v.sandboxes.map((s) => [
      `<strong>${esc(s.name)}</strong>`,
      esc(s.agent),
      badge(s.status, s.status === "running" ? "ok" : "done"),
      (s.workspaces || []).length ? `<span class="muted mono">${esc(s.workspaces.join(", "))}</span>` : badge("no host files", "ok"),
      `<div class="btns"><button type="button" data-op="shell" ${actAttr()}>Shell</button>
        <button type="button" data-op="stop" ${s.status === "running" ? "" : "disabled"} ${actAttr()}>Stop</button>
        <button type="button" data-op="rm" class="danger" ${actAttr()}>Remove</button></div>`,
    ]), (i) => `data-i="${i}"`) || `<div class="empty">No Docker Sandboxes yet.</div>`;
    el.querySelectorAll("tr[data-i]").forEach((tr) => {
      const s = v.sandboxes[Number(tr.dataset.i)];
      tr.querySelectorAll("button[data-op]").forEach((b) => b.addEventListener("click", async () => {
        const op = b.dataset.op;
        if (op === "shell") { openDockerSandbox(s); return; }
        if (op === "rm" && !armed(b)) return;
        b.disabled = true;
        try {
          await api(`/api/sbx/sandboxes/${enc(s.name)}/${op}`, { method: "POST" });
          toast(`${s.name}: ${op === "rm" ? "removed" : "stopped"}`);
        } catch (e) { toast(e.message, true); }
        drawDockerSandboxes();
      }));
    });
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

function openDockerSandbox(s) {
  openDrawer({
    kind: "Docker Sandbox · microVM", title: s.name, initial: "terminal",
    tabs: [
      { id: "terminal", label: "Terminal", render: (b) => {
        b.innerHTML = `<div class="toolbar"><span class="muted">A shell inside the microVM (<code>sbx exec -it</code>). A stopped sandbox is started first. Audited.</span></div><div class="term" id="dxTerm"></div>`;
        state.drawerCleanup = termInto($("dxTerm"), `/api/sbx/sandboxes/${enc(s.name)}/exec`);
      } },
      { id: "about", label: "Details", render: (b) => {
        b.innerHTML = `<dl class="kv"><dt>Agent</dt><dd>${esc(s.agent)}</dd><dt>Status</dt><dd>${esc(s.status)}</dd>
          <dt>ID</dt><dd class="mono">${esc(s.id)}</dd><dt>Created</dt><dd>${esc(s.created_at || "")}</dd>
          <dt>Workspaces</dt><dd>${esc((s.workspaces || []).join(", ") || "none — the agent sees no host files")}</dd></dl>`;
      } },
    ],
  });
}

// ---------- Governance view ----------
const ACTION_LABEL = { exec: "Shell into containers", apply: "Apply YAML / create", delete: "Delete resources", scale: "Scale, restart, suspend", fix: "Fix it (AI remediation)", "sandbox.create": "Create sandboxes" };

async function renderGovernance() {
  const el = $("governance");
  try {
    const [g, chain] = await Promise.all([api("/api/governance"), api("/api/audit/verify")]);
    const p = g.policy, sb = p.sandboxes || {}, mo = p.models || {}, ac = p.actions || {};
    const li = (k, v) => `<dt>${esc(k)}</dt><dd>${v}</dd>`;
    const list = (a, empty) => (a && a.length ? a.map((x) => `<code>${esc(x)}</code>`).join(" ") : `<span class="muted">${empty}</span>`);
    el.innerHTML = `
      <p class="muted">One policy governs which models may see cluster data, what can be changed, and what a sandbox may look like, on the cluster and on this machine. Every decision is sealed into the audit trail. Start your own with <code>kz policy init</code>, then <code>kz dashboard --policy policy.yaml</code>.</p>
      <div class="cards">
        <div class="card"><div class="label">Policy</div><div class="value sm">${esc(p.metadata?.name || "unnamed")}</div><div class="sub">${esc(p.source)}</div></div>
        <div class="card ${chain.ok ? "" : "alert"}"><div class="label">Audit chain</div><div class="value sm">${chain.ok ? "intact" : "BROKEN"}</div>
          <div class="sub">${chain.persistent ? `${esc(chain.entries)} entries in <span class="mono" title="${esc(chain.path)}">${esc(baseName(chain.path))}</span>` : "in memory only"}${chain.message ? `<br>${esc(chain.message)}` : ""}</div></div>
        <div class="card ${g.audit.denied ? "alert" : ""}"><div class="label">Denied</div><div class="value">${g.audit.denied}</div><div class="sub">refused by policy this session</div></div>
        <div class="card"><div class="label">Failed</div><div class="value">${g.audit.failed}</div><div class="sub">allowed but failed</div></div>
      </div>
      <div class="grid2">
        <div class="panel"><h3>What can be done</h3>
          ${table(["Action", ""], Object.entries(ACTION_LABEL).map(([k, label]) => [esc(label), g.actions[k] ? badge("allowed", "ok") : badge((ac.deny || []).includes(k) ? "denied by policy" : "read-only", "bad")]))}
          <dl class="kv" style="margin-top:10px">${li("Fix it strategies", list(ac.allowedStrategies, "all"))}</dl></div>
        <div class="panel"><h3>Models</h3><dl class="kv">
          ${li("Local only", mo.localOnly ? badge("yes — data stays on this machine or private network", "ok") : badge("no", "done"))}
          ${li("Providers", list(mo.allowedProviders, "any"))}</dl>
          <h3>Sandboxes</h3><dl class="kv">
          ${li("Images", list(sb.allowedImages, "any image"))}${li("Pinned by digest", sb.requireDigest ? "required" : "optional")}
          ${li("Lifetime", `default ${esc(sb.defaultTTL)}, at most ${esc(sb.maxTTL)}`)}${li("Resources", `≤ ${esc(sb.maxCPU)} CPU, ≤ ${esc(sb.maxMemory)}`)}
          ${li("Network", list(sb.networkModes, "none, web, open") + ` <span class="muted">default ${esc(sb.defaultNetwork)}</span>`)}
          ${li("Own kernel", sb.requireKernelIsolation ? "required (gVisor, Kata or microVM)" : "preferred")}
          ${li("Namespaces", list(sb.allowedNamespaces, "any"))}</dl></div>
      </div>
      <h3>Recent decisions</h3>
      <div class="toolbar"><a class="button" href="/api/audit/export?format=jsonl">Export JSONL</a>
        <a class="button" href="/api/audit/export?format=cloudevents">CloudEvents</a>
        <a class="button" href="/api/audit/export?format=otlp">OpenTelemetry (OTLP)</a>
        <span class="muted">Or stream to your SIEM: <code>kz audit export --format otlp --endpoint http://collector:4318/v1/logs</code></span></div>
      ${auditTable(g.decisions)}`;
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

function auditTable(entries) {
  return table(["#", "Time", "Who", "Action", "Target", "Result", "Identity"], entries.map((e) => [
    `<span class="muted">${esc(e.seq)}</span>`,
    esc(new Date(e.time).toLocaleString()),
    `<span class="muted">${esc(e.actor || e.source)}</span>`,
    esc(e.action),
    esc(e.target),
    e.result === "ok" ? badge("ok", "ok")
      : e.result === "denied" ? `${badge("denied", "bad")} <code>${esc(e.rule)}</code>`
        : `${badge("failed", "bad")} <span class="muted">${esc(e.error)}</span>`,
    e.identity ? `<span class="mono" title="${esc(e.spiffe)}">${esc(e.identity.replace("system:serviceaccount:", ""))}</span>` : "",
  ]), (i) => `title="hash ${esc(entries[i].hash)}"`) || `<div class="empty">Nothing audited yet.</div>`;
}

async function renderAuditTrail() {
  const el = $("audit");
  try {
    const [entries, chain] = await Promise.all([api("/api/audit"), api("/api/audit/verify")]);
    el.innerHTML = `
      <div class="toolbar">
        ${chain.ok ? badge("chain intact", "ok") : badge("chain broken", "bad")}
        <span class="muted">${chain.persistent ? `${esc(chain.entries)} entries, hash-chained in <span class="mono" title="${esc(chain.path)}">${esc(baseName(chain.path))}</span>. Check any time with <code>kz audit verify</code>.` : "Kept in memory only."}</span>
        <a class="button" href="/api/audit/export?format=jsonl">Export</a>
      </div>
      ${chain.ok ? "" : errorBox(chain.message)}
      ${auditTable(entries)}`;
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

// ---------- registration ----------
views.sandboxes = { title: "Sandboxes", render: renderSandboxes, live: true };
views.governance = { title: "AI governance", render: renderGovernance, live: true };
views.audit = { title: "Audit trail", render: renderAuditTrail, live: true };

// A view change from a link (e.g. "Details" → #governance) closes any drawer.
window.addEventListener("hashchange", () => closeDrawer());

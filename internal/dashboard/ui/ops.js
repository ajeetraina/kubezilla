// KubeZilla dashboard — port-forward, workload logs, Secret editor and
// streamed chat. Loaded before app.js; only defines functions, which use
// app.js helpers ($, esc, api, …) when called.
"use strict";

// ---------- Port-forward ----------
function forwardLink(f) {
  return `<a href="${esc(f.url)}" target="_blank" rel="noopener noreferrer" class="mono">${esc(f.url)}</a>`;
}

async function stopForward(id) {
  await api(`/api/portforward/${enc(id)}`, { method: "DELETE" });
  toast("Port-forward stopped");
}

// forwardTab renders a "forward a port" form for a pod or a service, plus the
// forwards already open to it.
function forwardTab(body, target) {
  const isSvc = target.kind === "service";
  if (!canAct()) {
    body.innerHTML = `<div class="empty">${readOnlyTitle}. Restart <code>kz dashboard</code> without <code>--read-only</code> to port-forward.</div>`;
    return;
  }
  body.innerHTML = `
    <div class="toolbar">
      <label>${isSvc ? "Service port" : "Container port"} <input type="number" id="fwdPort" min="1" max="65535" placeholder="${isSvc ? "first port" : "first declared"}" style="width:130px"></label>
      <button type="button" class="primary" id="fwdStart">⇄ Forward</button>
    </div>
    <p class="muted">Opens a local port on <code>127.0.0.1</code> that tunnels to ${isSvc ? "a ready pod behind this service (its targetPort)" : "this pod"}, like <code>kubectl port-forward</code>. Audited; stopped when the dashboard exits.</p>
    <div id="fwdList"></div>`;
  const mine = (f) => f.namespace === target.namespace && f.kind === target.kind && f.name === target.name;
  const load = async () => {
    try {
      const all = (await api("/api/portforward")).filter(mine);
      const el = $("fwdList");
      if (!el) return;
      el.innerHTML = all.length ? table(["Local", "Target", ""], all.map((f) => [
        forwardLink(f), `${esc(f.pod)}:${f.remotePort}${f.lastError ? `<div class="warnline">⚠ ${esc(f.lastError)}</div>` : ""}`,
        `<button type="button" class="small danger" data-id="${esc(f.id)}">Stop</button>`])) : "";
      el.querySelectorAll("button[data-id]").forEach((b) => b.addEventListener("click", async () => {
        try { await stopForward(b.dataset.id); load(); } catch (e) { toast(e.message, true); }
      }));
    } catch (e) { $("fwdList") && ($("fwdList").innerHTML = errorBox(e)); }
  };
  $("fwdStart").addEventListener("click", async () => {
    const btn = $("fwdStart");
    btn.disabled = true;
    try {
      const f = await api("/api/portforward", { json: { ...target, port: Number($("fwdPort").value) || 0 } });
      toast(`Forwarding ${f.url} → ${f.pod}:${f.remotePort}`);
      load();
    } catch (e) { toast(e.message, true); }
    btn.disabled = false;
  });
  load();
}

async function renderForwards() {
  const el = $("forwards");
  try {
    const all = await api("/api/portforward");
    el.innerHTML = `<p class="muted">Local ports tunnelled into the cluster. Start one from a pod (⇄ Forward tab) or a Service in <em>All resources</em>.</p>`
      + (table(["Local", "Namespace", "Target", "Pod", "Started", ""], all.map((f) => [
        forwardLink(f), esc(f.namespace), `${esc(f.kind)}/${esc(f.name)}:${f.port}`,
        `${esc(f.pod)}:${f.remotePort}${f.lastError ? `<div class="warnline">⚠ ${esc(f.lastError)}</div>` : ""}`, age(f.started),
        `<button type="button" class="small danger" data-id="${esc(f.id)}" ${actAttr()}>Stop</button>`]))
      || `<div class="empty">No active port-forwards.</div>`);
    el.querySelectorAll("button[data-id]").forEach((b) => b.addEventListener("click", async () => {
      try { await stopForward(b.dataset.id); renderForwards(); } catch (e) { toast(e.message, true); }
    }));
  } catch (e) { el.innerHTML = errorBox(e); }
}

// ---------- Workload logs (all pods, merged) ----------
function podColor(name) {
  let h = 0;
  for (const c of name) h = (h * 31 + c.charCodeAt(0)) >>> 0;
  return `hsl(${h % 360} 70% 68%)`;
}

const MAX_LOG_DOM_LINES = 5000;

function openWorkloadLogs(kind, resource, row) {
  openDrawer({
    kind: `${kind} · logs from every pod`,
    title: `${row.namespace}/${row.name}`,
    tabs: [{ id: "logs", label: "Logs", render: (b) => workloadLogs(b, resource, row) }],
  });
}

function workloadLogs(body, resource, row) {
  body.innerHTML = `
    <div class="toolbar">
      <label>Tail <select id="wlTail"><option>50</option><option selected>100</option><option>500</option><option>1000</option></select></label>
      <label>Since <select id="wlSince"><option value="">all</option><option>5m</option><option>1h</option><option>24h</option></select></label>
      <label>Container <input type="text" id="wlContainer" placeholder="all" style="width:110px"></label>
      <label class="toggle"><input type="checkbox" id="wlFollow" checked> Follow</label>
      <button type="button" id="wlReload">Reload</button>
    </div>
    <div class="muted" id="wlMeta"></div>
    <pre class="logs" id="wlLogs"></pre>`;
  let es = null, queue = [], raf = 0;
  const pre = $("wlLogs");
  const flush = () => {
    raf = 0;
    const atBottom = pre.scrollTop + pre.clientHeight >= pre.scrollHeight - 30;
    const frag = document.createDocumentFragment();
    for (const l of queue) {
      const div = document.createElement("div");
      if (l.pod) {
        const tag = document.createElement("span");
        tag.style.color = podColor(l.pod);
        tag.textContent = `${l.pod}/${l.container} `;
        div.appendChild(tag);
      }
      const txt = document.createElement("span");
      if (l.error) txt.style.color = "var(--bad)";
      txt.textContent = l.line;
      div.appendChild(txt);
      frag.appendChild(div);
    }
    queue = [];
    pre.appendChild(frag);
    while (pre.childElementCount > MAX_LOG_DOM_LINES) pre.firstElementChild.remove();
    if (atBottom) pre.scrollTop = pre.scrollHeight;
  };
  const push = (l) => { queue.push(l); if (!raf) raf = requestAnimationFrame(flush); };
  const stop = () => { if (es) { es.close(); es = null; } if (raf) { cancelAnimationFrame(raf); raf = 0; } };
  const start = () => {
    stop();
    pre.textContent = "";
    queue = [];
    const p = new URLSearchParams({ tail: $("wlTail").value, follow: String($("wlFollow").checked) });
    if ($("wlSince").value) p.set("since", $("wlSince").value);
    if ($("wlContainer").value.trim()) p.set("container", $("wlContainer").value.trim());
    es = new EventSource(`/api/workloads/${enc(resource)}/${enc(row.namespace)}/${enc(row.name)}/logs?${p}`);
    es.addEventListener("meta", (e) => {
      const m = JSON.parse(e.data);
      $("wlMeta").innerHTML = `${m.pods.length} pod${m.pods.length === 1 ? "" : "s"}: ${m.pods.map((n) => `<span style="color:${podColor(n)}">${esc(n)}</span>`).join(" ")}`
        + (m.omittedPods ? ` · ${badge(`${m.omittedPods} more pods not shown (max ${m.maxPods})`, "warn")}` : "");
      if (!m.pods.length) pre.textContent = "(no running pods)";
    });
    es.onmessage = (e) => push(JSON.parse(e.data));
    es.addEventListener("end", () => { push({ line: "— end of stream —", error: false }); stop(); });
    es.onerror = () => { if (es) { push({ line: "— connection closed —", error: true }); stop(); } };
  };
  ["wlTail", "wlSince", "wlFollow"].forEach((id) => $(id).addEventListener("change", start));
  $("wlContainer").addEventListener("keydown", (e) => { if (e.key === "Enter") start(); });
  $("wlReload").addEventListener("click", start);
  start();
  state.drawerCleanup = stop;
}

// ---------- Secret editor (decoded key/value pairs) ----------
async function secretEditor(body, row) {
  const base = `/api/secrets/${enc(row.namespace)}/${enc(row.name)}`;
  body.innerHTML = `<div id="secBox">loading…</div>`;
  let sec;
  try { sec = await api(base); } catch (e) { $("secBox").innerHTML = errorBox(e); return; }
  // Rows: {key, from, keep (value untouched on the server), value, binary, shown, removed}
  const rows = sec.keys.map((k) => ({ key: k.key, from: k.key, keep: true, value: "", binary: k.binary, size: k.size, shown: false }));
  const ro = !canAct() || sec.immutable;
  const draw = () => {
    const box = $("secBox");
    if (!box) return;
    box.innerHTML = `
      <div class="toolbar">
        ${badge(sec.type, "done")} <span class="muted">resourceVersion ${esc(sec.resourceVersion)}</span>
        ${sec.immutable ? badge("immutable", "warn") : ""}
        <button type="button" id="secAdd" ${ro ? "disabled" : ""}>＋ Add key</button>
        <button type="button" class="primary" id="secSave" ${ro ? `disabled title="${sec.immutable ? "Immutable Secret" : readOnlyTitle}"` : ""}>Save</button>
        <button type="button" id="secReload">Reload</button>
      </div>
      <p class="muted">Values are decoded and stay hidden until you reveal them. Binary values are edited as base64. Saving updates the Secret only if nobody changed it since you loaded it; the audit log records key names, never values.</p>
      <table class="secrets"><thead><tr><th>Key</th><th>Value</th><th></th></tr></thead><tbody>
      ${rows.map((r, i) => `<tr data-i="${i}">
        <td><input type="text" class="mono" data-f="key" value="${esc(r.key)}" ${ro ? "disabled" : ""} style="width:100%"></td>
        <td>${r.shown || !r.keep
          ? `<textarea class="code" data-f="value" rows="${Math.min(8, Math.max(1, (r.value.match(/\n/g) || []).length + 1))}" spellcheck="false" ${ro ? "disabled" : ""} style="width:100%;min-height:0">${esc(r.value)}</textarea>`
          : `<span class="muted">•••••• (${r.size} bytes)</span>`}
          ${r.binary ? ` ${badge("binary · base64", "warn")}` : ""}</td>
        <td class="actions">
          ${r.keep && !r.shown ? `<button type="button" class="small" data-a="reveal">Reveal</button>` : ""}
          ${r.shown || !r.keep ? `<button type="button" class="small" data-a="copy">Copy</button>` : ""}
          <button type="button" class="small danger" data-a="remove" ${ro ? "disabled" : ""}>✕</button>
        </td></tr>`).join("")}
      </tbody></table>
      ${rows.length ? "" : `<div class="empty">This Secret has no keys.</div>`}
      <div id="secResult"></div>`;
    box.querySelectorAll("tr[data-i]").forEach((tr) => {
      const r = rows[Number(tr.dataset.i)];
      tr.querySelector('[data-f="key"]').addEventListener("input", (e) => { r.key = e.target.value; });
      tr.querySelector('[data-f="value"]')?.addEventListener("input", (e) => { r.value = e.target.value; r.keep = false; });
      tr.querySelectorAll("button[data-a]").forEach((b) => b.addEventListener("click", async () => {
        if (b.dataset.a === "remove") { rows.splice(rows.indexOf(r), 1); draw(); return; }
        if (b.dataset.a === "copy") { navigator.clipboard.writeText(r.value).then(() => toast("Copied")); return; }
        try {
          const v = await api(`${base}/value?key=${enc(r.from)}`);
          Object.assign(r, { value: v.value, binary: v.binary, shown: true });
          draw();
        } catch (e) { toast(e.message, true); }
      }));
    });
    $("secAdd").addEventListener("click", () => { rows.push({ key: "", from: "", keep: false, value: "", binary: false, size: 0, shown: true }); draw(); });
    $("secReload").addEventListener("click", () => secretEditor(body, row));
    $("secSave").addEventListener("click", save);
  };
  const save = async () => {
    const entries = rows.map((r) => (r.keep
      ? { key: r.key.trim(), keep: true, from: r.from }
      : { key: r.key.trim(), value: r.value, binary: r.binary }));
    try {
      const res = await api(base, { json: { resourceVersion: sec.resourceVersion, entries } });
      if (res.result === "unchanged") { toast("No changes"); return; }
      toast(`Saved ${row.name}: ${["added", "changed", "removed"].map((k) => res[k].length ? `${k} ${res[k].join(", ")}` : "").filter(Boolean).join("; ")}`);
      secretEditor(body, row);
    } catch (e) {
      $("secResult").innerHTML = errorBox(e);
    }
  };
  draw();
}

// ---------- Streamed chat ----------
// streamChat posts a chat turn with ?stream=1 and reads the SSE reply,
// calling onText with the reply so far. Resolves with the "done" payload.
async function streamChat(endpoint, messages, signal, onText) {
  const url = endpoint + (endpoint.includes("?") ? "&" : "?") + "stream=1";
  const res = await fetch(url, {
    method: "POST", signal,
    headers: { "Content-Type": "application/json", "X-KubeZilla": "1", Accept: "text/event-stream" },
    body: JSON.stringify({ messages }),
  });
  const type = res.headers.get("Content-Type") || "";
  if (!res.ok || !type.includes("text/event-stream")) {
    const b = type.includes("application/json") ? await res.json() : await res.text();
    throw new Error((b && b.error) || b || res.statusText);
  }
  const reader = res.body.getReader();
  const dec = new TextDecoder();
  let buf = "", text = "", done = null;
  for (;;) {
    const { value, done: eof } = await reader.read();
    if (eof) break;
    buf += dec.decode(value, { stream: true });
    let i;
    while ((i = buf.indexOf("\n\n")) >= 0) {
      const block = buf.slice(0, i);
      buf = buf.slice(i + 2);
      let ev = "message", data = "";
      for (const line of block.split("\n")) {
        if (line.startsWith("event:")) ev = line.slice(6).trim();
        else if (line.startsWith("data:")) data += line.slice(5).trimStart();
      }
      if (!data) continue;
      const d = JSON.parse(data);
      if (ev === "message" && d.delta) { text += d.delta; onText(text); }
      else if (ev === "done") done = d;
      else if (ev === "error") throw new Error(d.error);
    }
  }
  if (!done) throw new Error("the reply stream ended early");
  return done;
}

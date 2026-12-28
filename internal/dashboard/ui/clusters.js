// KubeZilla dashboard — cluster picker, sign-in badge, and the
// "Releases & GitOps" view. Loaded after app.js and shares its globals.
"use strict";

// ---------- cluster picker (kubeconfig contexts) ----------
function clusterLabel(c) {
  return `${esc(c.server || "in-cluster")} · ${esc(c.kubernetesVersion || "")} · kz ${esc(c.version)}
    · ${c.enableActions ? badge(c.login ? "RBAC per user" : "manage mode", "warn") : badge("read-only", "ok")}`;
}

async function setupContextPicker() {
  let data;
  try { data = await api("/api/contexts"); } catch (_) { return; }
  if (!data.switchable || !data.contexts.length) return;
  const label = document.createElement("label");
  label.innerHTML = `Cluster <select id="ctxSelect" title="kubeconfig context">${data.contexts.map((c) =>
    `<option value="${esc(c.name)}" title="${esc(c.server)}">${esc(c.name)}</option>`).join("")}</select>`;
  document.querySelector(".topbar .controls").prepend(label);
  const sel = $("ctxSelect");
  sel.value = data.current;
  sel.dataset.current = data.current;
  sel.addEventListener("change", () => switchContext(sel));
}

async function switchContext(sel) {
  const name = sel.value;
  sel.disabled = true;
  $("cluster").textContent = `switching to ${name}…`;
  try {
    await api("/api/contexts/switch", { json: { name } });
    sel.dataset.current = name;
    // Everything cached belongs to the old cluster: drop it.
    closeDrawer();
    state.ns = "";
    state.kinds = [];
    state.pods = [];
    state.podChats = {};
    state.clusterChat = [];
    $("create").dataset.ready = "";
    $("assistant").dataset.ready = "";
    state.config = await api("/api/config");
    $("cluster").innerHTML = clusterLabel(state.config);
    const nsSel = $("ns");
    nsSel.innerHTML = `<option value="">All namespaces</option>`;
    try {
      const nss = await api("/api/namespaces");
      nsSel.insertAdjacentHTML("beforeend", nss.map((n) => `<option>${esc(n)}</option>`).join(""));
    } catch (_) { /* RBAC may forbid listing namespaces */ }
    toast(`Switched to ${name}`);
    refresh();
  } catch (e) {
    sel.value = sel.dataset.current;
    toast(`Could not switch to ${name}: ${e.message}`, true);
    if (state.config) $("cluster").innerHTML = clusterLabel(state.config);
  } finally {
    sel.disabled = false;
  }
}

// ---------- signed-in user (OIDC mode) ----------
async function setupUserBadge() {
  let me;
  try { me = await api("/api/me"); } catch (_) { return; }
  if (!me.login) return;
  const box = document.createElement("div");
  box.className = "whoami";
  box.innerHTML = `<span title="${esc((me.groups || []).join(", ") || "no groups")}">👤 ${esc(me.user)}</span>
    <button type="button" class="small" id="logout">Sign out</button>`;
  document.querySelector(".topbar .controls").append(box);
  // Many users may not list namespaces cluster-wide: let them type one.
  const nsBox = document.createElement("input");
  nsBox.type = "search";
  nsBox.placeholder = "Go to namespace";
  nsBox.title = "Type a namespace you have access to, then Enter";
  nsBox.style.width = "140px";
  $("ns").after(nsBox);
  nsBox.addEventListener("keydown", (e) => {
    const v = nsBox.value.trim();
    if (e.key !== "Enter" || !/^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/.test(v)) return;
    const sel = $("ns");
    if (![...sel.options].some((o) => o.value === v)) sel.insertAdjacentHTML("beforeend", `<option>${esc(v)}</option>`);
    sel.value = v;
    sel.dispatchEvent(new Event("change"));
    nsBox.value = "";
  });
  $("logout").addEventListener("click", async () => {
    try { await api("/auth/logout", { method: "POST" }); } catch (_) { /* cookie is cleared anyway */ }
    location.href = "/auth/login";
  });
}

// ---------- Releases & GitOps ----------
const syncKind = (s) => ({ Synced: "ok", OutOfSync: "warn" }[s] || "done");
const healthKind = (h) => ({ Healthy: "ok", Progressing: "info", Suspended: "done", Missing: "warn", Degraded: "bad" }[h] || "done");
const readyKind = (r) => ({ True: "ok", False: "bad" }[r] || "warn");
const helmKind = (s) => ({ deployed: "ok", failed: "bad", superseded: "done", uninstalled: "done" }[s] || "warn");

function openRef(ref) {
  if (ref.kind === "Pod") return openTopoNode(ref);
  if (!ref.resource) return toast(`${ref.kind} is not served by this cluster`, true);
  openResource({ group: ref.group, version: ref.version, resource: ref.resource, namespaced: ref.namespaced, kind: ref.kind },
    { namespace: ref.namespace, name: ref.name });
}

function refsTable(body, refs) {
  if (!refs.length) { body.innerHTML = `<div class="empty">No resources reported.</div>`; return; }
  body.innerHTML = table(["Kind", "Namespace", "Name", "Status"],
    refs.map((r) => [esc(r.kind), esc(r.namespace || "—"), esc(r.name),
      [r.status ? badge(r.status, syncKind(r.status)) : "", r.health ? badge(r.health, healthKind(r.health)) : ""].join(" ")]),
    (i) => `class="clickable" data-i="${i}"`);
  body.querySelectorAll("tr[data-i]").forEach((tr) => tr.addEventListener("click", () => openRef(refs[Number(tr.dataset.i)])));
}

function openHelmRelease(ns, name) {
  let detail = null;
  const load = async () => { detail = detail || await api(`/api/helm/releases/${enc(ns)}/${enc(name)}`); return detail; };
  openDrawer({
    kind: "Helm release", title: `${ns}/${name}`, tabs: [
      { id: "history", label: "History", render: async (b) => {
        try {
          const d = await load();
          b.innerHTML = `<p class="muted">Values and rendered manifests are never shown: they can hold secrets.</p>` + table(
            ["Revision", "Status", "Chart", "App version", "Updated", "Description"],
            d.history.map((h) => [String(h.revision), badge(h.status, helmKind(h.status)), esc(`${h.chart}-${h.chartVersion}`),
              esc(h.appVersion), `${age(h.updated)} ago`, `<span class="muted">${esc(h.description)}</span>`]));
        } catch (e) { b.innerHTML = errorBox(e); }
      } },
      { id: "resources", label: "Resources", render: async (b) => {
        try { refsTable(b, (await load()).resources); } catch (e) { b.innerHTML = errorBox(e); }
      } },
    ],
  });
}

function openGitOpsApp(a) {
  const tabs = [
    { id: "status", label: "Status", render: (b) => {
      b.innerHTML = `<dl class="kv">
        <dt>Source</dt><dd><code>${esc(a.source || "—")}</code></dd>
        <dt>Revision</dt><dd><code>${esc(a.revision || "—")}</code></dd>
        ${a.target ? `<dt>Destination</dt><dd>${esc(a.target)}</dd>` : ""}
        ${a.reason ? `<dt>Reason</dt><dd>${esc(a.reason)}</dd>` : ""}
        ${a.message ? `<dt>Message</dt><dd>${esc(a.message)}</dd>` : ""}
        ${a.suspended ? `<dt>Suspended</dt><dd>${badge("suspended", "warn")}</dd>` : ""}
      </dl>${a.helmRelease ? `<button type="button" id="goHelm">Open Helm release ${esc(a.helmRelease)}</button>` : ""}`;
      $("goHelm")?.addEventListener("click", () => { const [ns, n] = a.helmRelease.split("/"); openHelmRelease(ns, n); });
    } },
    { id: "resources", label: `Resources (${a.resources.length})`, render: (b) => refsTable(b, a.resources) },
    { id: "yaml", label: "YAML", render: (b) => yamlView(b, { group: a.group, version: a.version, resource: a.resource, namespaced: true, kind: a.kind }, a) },
  ];
  openDrawer({ kind: a.kind, title: `${a.namespace}/${a.name}`, tabs });
}

async function renderReleases() {
  const el = $("releases");
  try {
    const [helm, gitops] = await Promise.all([
      api(`/api/helm/releases${qs()}`).catch((e) => ({ error: e })),
      api(`/api/gitops${qs()}`),
    ]);
    const parts = [];
    (gitops.errors || []).forEach((e) => parts.push(errorBox(e)));

    let helmHTML;
    if (helm.error) helmHTML = errorBox(helm.error);
    else if (!helm.releases.length) helmHTML = `<div class="empty">No Helm releases in scope.</div>`;
    else {
      helmHTML = table(["Namespace", "Release", "Chart", "App version", "Status", "Revision", "Updated"],
        helm.releases.map((r) => [esc(r.namespace), `<strong>${esc(r.name)}</strong>`, esc(`${r.chart}-${r.chartVersion}`),
          esc(r.appVersion), badge(r.status, helmKind(r.status)), String(r.revision), `${age(r.updated)} ago`]),
        (i) => `class="clickable" data-helm="${i}"`);
    }
    parts.push(`<div class="panel"><h4>Helm releases</h4>${helmHTML}</div>`);

    const argo = gitops.apps.filter((a) => a.tool === "argocd");
    const flux = gitops.apps.filter((a) => a.tool !== "argocd");
    if (gitops.argocd.installed) {
      parts.push(`<div class="panel"><h4>Argo CD applications</h4>${argo.length ? table(
        ["Namespace", "Application", "Sync", "Health", "Source", "Destination"],
        argo.map((a) => [esc(a.namespace), `<strong>${esc(a.name)}</strong>`, badge(a.sync || "Unknown", syncKind(a.sync)),
          badge(a.health || "Unknown", healthKind(a.health)), `<span class="muted">${esc(a.source)}</span>`, esc(a.target)]),
        (i) => `class="clickable" data-app="${gitops.apps.indexOf(argo[i])}"`) : `<div class="empty">No Applications in scope.</div>`}</div>`);
    }
    if (gitops.fluxKustomizations.installed || gitops.fluxHelmReleases.installed) {
      parts.push(`<div class="panel"><h4>Flux</h4>${flux.length ? table(
        ["Namespace", "Name", "Kind", "Ready", "Source", "Revision", "Message"],
        flux.map((a) => [esc(a.namespace), `<strong>${esc(a.name)}</strong>`, esc(a.kind),
          badge(a.suspended ? "Suspended" : a.ready === "True" ? "Ready" : a.reason || a.ready, a.suspended ? "warn" : readyKind(a.ready)),
          `<span class="muted">${esc(a.source)}</span>`, `<code>${esc(a.revision)}</code>`, `<span class="muted">${esc(a.message)}</span>`]),
        (i) => `class="clickable" data-app="${gitops.apps.indexOf(flux[i])}"`) : `<div class="empty">No Kustomizations or HelmReleases in scope.</div>`}</div>`);
    }
    if (!gitops.argocd.installed && !gitops.fluxKustomizations.installed && !gitops.fluxHelmReleases.installed) {
      parts.push(`<p class="muted">Argo CD and Flux are not installed in this cluster; their status appears here when they are.</p>`);
    }
    el.innerHTML = `<div class="stack">${parts.join("")}</div>`;
    el.querySelectorAll("tr[data-helm]").forEach((tr) => tr.addEventListener("click", () => {
      const r = helm.releases[Number(tr.dataset.helm)];
      openHelmRelease(r.namespace, r.name);
    }));
    el.querySelectorAll("tr[data-app]").forEach((tr) => tr.addEventListener("click", () => openGitOpsApp(gitops.apps[Number(tr.dataset.app)])));
  } catch (e) {
    el.innerHTML = errorBox(e);
  }
}

views.releases = { title: "Releases & GitOps", render: renderReleases, live: true };
setupContextPicker();
setupUserBadge();

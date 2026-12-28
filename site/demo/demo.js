// KubeZilla static demo: answers the dashboard's API from recorded fixtures so
// the real UI (app.js, unchanged) runs without a cluster. Loaded before app.js.
"use strict";
(() => {
  const realFetch = window.fetch.bind(window);
  const fixtures = realFetch("demo/fixtures.json").then((r) => r.json());
  const json = (v, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
  const text = (v) => new Response(v, { status: 200, headers: { "Content-Type": "text/plain" } });
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

  const state = { phase: "before", audit: [], fix: null, llm: null };
  const audit = (action, target) => state.audit.unshift({ time: new Date().toISOString(), action, target, result: "ok" });
  const snap = (F, key) => F[state.phase][key];

  function metrics(F) {
    // metrics-server data is synthesized for the demo; everything else is recorded.
    const pods = snap(F, "/api/pods") || [];
    const nodes = (snap(F, "/api/topology")?.nodes || []).filter((n) => n.kind === "Node");
    const seed = (s) => [...s].reduce((a, c) => (a * 31 + c.charCodeAt(0)) % 997, 7);
    return {
      available: true,
      nodes: nodes.map((n, i) => {
        const cpu = 380 + (seed(n.name) % 600), mem = (1.4 + (seed(n.name) % 9) / 10) * 2 ** 30;
        return { name: n.name, cpuMilli: cpu, memoryBytes: mem, cpuCapMilli: 4000, memoryCapBytes: 8 * 2 ** 30,
          cpuPct: (100 * cpu) / 4000, memPct: (100 * mem) / (8 * 2 ** 30) + i * 3 };
      }),
      pods: pods.map((p) => ({ namespace: p.namespace, name: p.name,
        cpuMilli: p.name.startsWith("checkout") && state.phase === "before" ? 2 : 3 + (seed(p.name) % 60),
        memoryBytes: (8 + (seed(p.name) % 90)) * 2 ** 20 })).sort((a, b) => b.cpuMilli - a.cpuMilli),
    };
  }

  function fixStatus(F) {
    const f = state.fix;
    const rec = F.fix.final.events;
    const t0 = new Date(rec[0].time).getTime();
    // Replay the real timeline, with the 30s stability wait compressed to ~6s.
    const offsets = rec.map((e) => Math.min((new Date(e.time).getTime() - t0) / 5, 7000));
    const elapsed = Date.now() - f.started;
    // Shift the recorded "token expires HH:MM:SS" to match the replay.
    const expires = new Date(f.started + 10 * 60 * 1000).toTimeString().slice(0, 8);
    const shown = rec.filter((_, i) => offsets[i] <= elapsed).map((e, i) => ({
      ...e, time: new Date(f.started + offsets[i]).toISOString(),
      message: e.message.replace(/token expires \d\d:\d\d:\d\d/, `token expires ${expires}`),
    }));
    const done = shown.length === rec.length;
    if (done && state.phase === "before") {
      state.phase = "after";
      audit(`Fix:${f.job.strategy}→verified`, `deployments ${f.job.namespace}/${f.job.deployment}`);
    }
    return { ...f.job, state: done ? F.fix.final.state : "running", events: shown };
  }

  function chatReply(rec, msgs, who) {
    const last = msgs[msgs.length - 1].content.trim();
    const hit = rec && (rec[last] || Object.entries(rec).find(([k]) => k.toLowerCase() === last.toLowerCase())?.[1]);
    if (hit) return hit;
    const any = rec && Object.values(rec)[0];
    return {
      reply: `*This is the static demo, so I can only replay recorded answers. Try one of the suggestions — or install \`kz\` and ask ${who} anything with your own model.*\n\n${any ? "Here's what I said when asked something similar:\n\n" + any.reply : ""}`,
      model: any?.model || "demo", latencyMs: 0, contextBytes: any?.contextBytes || 0,
    };
  }

  function applyYAML(body) {
    const docs = body.yaml.split(/^---\s*$/m).filter((d) => /kind:/.test(d));
    const results = docs.map((d) => ({
      kind: (d.match(/^kind:\s*(\S+)/m) || [])[1] || "?",
      name: (d.match(/^\s{2}name:\s*(\S+)/m) || [])[1] || "?",
      namespace: (d.match(/^\s{2}namespace:\s*(\S+)/m) || [])[1] || body.namespace || "",
      result: "created",
    }));
    if (!body.dryRun) results.forEach((r) => audit("Apply (demo — nothing saved)", `${r.kind} ${r.namespace}/${r.name}`));
    return { dryRun: body.dryRun, results };
  }

  // Releases & GitOps are synthesized for the demo (the recorded cluster has neither).
  const ago = (h) => new Date(Date.now() - h * 3600e3).toISOString();
  const helmRow = (namespace, name, chart, chartVersion, appVersion, status, revision, h) =>
    ({ namespace, name, chart, chartVersion, appVersion, status, revision, revisions: revision, updated: ago(h), description: status === "deployed" ? "Upgrade complete" : "Upgrade failed: context deadline exceeded" });
  const ref = (group, version, resource, kind, namespace, name) => ({ group, version, resource, kind, namespace, name, namespaced: true });
  const DEMO_HELM = [
    { release: helmRow("monitoring", "kube-prometheus-stack", "kube-prometheus-stack", "65.1.0", "v0.77.1", "deployed", 4, 30),
      history: [4, 3, 2, 1].map((r) => helmRow("monitoring", "kube-prometheus-stack", "kube-prometheus-stack", r === 4 ? "65.1.0" : "61.3.2", "v0.77.1", r === 4 ? "deployed" : "superseded", r, 30 + (4 - r) * 200)),
      resources: [ref("apps", "v1", "deployments", "Deployment", "monitoring", "kube-prometheus-stack-operator"), ref("", "v1", "services", "Service", "monitoring", "kube-prometheus-stack-prometheus")] },
    { release: helmRow("shop", "redis", "redis", "20.2.1", "7.4.1", "failed", 2, 3),
      history: [helmRow("shop", "redis", "redis", "20.2.1", "7.4.1", "failed", 2, 3), helmRow("shop", "redis", "redis", "19.6.4", "7.2.5", "superseded", 1, 400)],
      resources: [ref("apps", "v1", "statefulsets", "StatefulSet", "shop", "redis-master"), ref("", "v1", "services", "Service", "shop", "redis-master")] },
  ];
  const DEMO_GITOPS = {
    argocd: { installed: true, version: "v1alpha1" }, fluxKustomizations: { installed: true, version: "v1" }, fluxHelmReleases: { installed: true, version: "v2" }, errors: [],
    apps: [
      { tool: "argocd", kind: "Application", group: "argoproj.io", version: "v1alpha1", resource: "applications", namespace: "argocd", name: "storefront",
        source: "https://github.com/example/storefront deploy/prod@main", revision: "9f2c1e7", target: "https://kubernetes.default.svc shop",
        sync: "OutOfSync", health: "Degraded", message: "Deployment \"checkout\" exceeded its progress deadline",
        resources: [{ ...ref("apps", "v1", "deployments", "Deployment", "shop", "checkout"), status: "OutOfSync", health: "Degraded" }, { ...ref("", "v1", "services", "Service", "shop", "checkout"), status: "Synced", health: "Healthy" }] },
      { tool: "flux-kustomization", kind: "Kustomization", group: "kustomize.toolkit.fluxcd.io", version: "v1", resource: "kustomizations", namespace: "flux-system", name: "infra",
        source: "GitRepository/flux-system ./infrastructure", revision: "main@sha1:51ad0b3", ready: "True", reason: "ReconciliationSucceeded", message: "Applied revision: main@sha1:51ad0b3", resources: [] },
      { tool: "flux-helmrelease", kind: "HelmRelease", group: "helm.toolkit.fluxcd.io", version: "v2", resource: "helmreleases", namespace: "shop", name: "redis",
        source: "redis@20.2.1", revision: "20.2.1", ready: "False", reason: "UpgradeFailed", message: "Helm upgrade failed: context deadline exceeded", helmRelease: "shop/redis", resources: [] },
    ],
  };
  const DEMO_POLICY = { apiVersion: "kubezilla.dev/v1alpha1", kind: "Policy", metadata: { name: "default" }, source: "built-in", models: {}, actions: {},
    sandboxes: { defaultTTL: "1h", maxTTL: "24h", maxCPU: "4", maxMemory: "8Gi", defaultNetwork: "none" } };
  const DEMO_TEMPLATES = [
    { id: "python", title: "Python", image: "python:3.13-slim", description: "Python 3.13 with pip, for notebooks, scripts and agent tools.", shell: "bash", cpu: "1", memory: "1Gi" },
    { id: "node", title: "Node.js", image: "node:22-slim", description: "Node.js 22 LTS with npm, for JavaScript agents and MCP servers.", shell: "bash", cpu: "1", memory: "1Gi" },
    { id: "ubuntu", title: "Ubuntu", image: "ubuntu:24.04", description: "A general-purpose Ubuntu 24.04 shell.", shell: "bash", cpu: "500m", memory: "512Mi" },
    { id: "alpine", title: "Alpine", image: "alpine:3.21", description: "A tiny BusyBox shell that starts in a second.", shell: "sh", cpu: "250m", memory: "256Mi" },
    { id: "custom", title: "Custom image", image: "", description: "Any image the policy allows.", shell: "sh", cpu: "500m", memory: "512Mi" },
  ];
  function studioPreview(b) {
    const t = DEMO_TEMPLATES.find((x) => x.id === (b.template || "python")) || DEMO_TEMPLATES[0];
    const name = b.name || `${t.id}-demo1`, ns = b.namespace || "default", net = b.network || "none";
    const yaml = `apiVersion: agents.x-k8s.io/v1beta1\nkind: Sandbox\nmetadata:\n  name: ${name}\n  namespace: ${ns}\n  labels: {app.kubernetes.io/managed-by: kubezilla, kubezilla.dev/network: ${net}}\nspec:\n  shutdownPolicy: Delete\n  shutdownTime: "${new Date(Date.now() + (b.ttlMinutes || 60) * 60000).toISOString().slice(0, 19)}Z"\n  podTemplate:\n    spec:\n      automountServiceAccountToken: false\n      securityContext: {runAsNonRoot: true, runAsUser: 1000, seccompProfile: {type: RuntimeDefault}}\n      containers:\n      - name: sandbox\n        image: ${b.image || t.image}\n        resources: {limits: {cpu: "${b.cpu || t.cpu}", memory: ${b.memory || t.memory}}}\n        securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}\n` +
      (net === "open" ? "" : `---\napiVersion: networking.k8s.io/v1\nkind: NetworkPolicy\nmetadata: {name: kz-sandbox-${name}, namespace: ${ns}}\nspec:\n  podSelector: {matchLabels: {kubezilla.dev/sandbox: ${name}}}\n  policyTypes: [Ingress, Egress]\n  ingress: []\n  egress: ${net === "web" ? "[DNS to kube-dns, TCP 80/443 to the internet except private ranges]" : "[]"}\n`);
    return { namespace: ns, name, yaml, decision: { allowed: true }, isolation: { kind: "runc", kernelIsolated: false }, request: { ...b, network: net, ttlMinutes: b.ttlMinutes || 60 } };
  }

  async function route(F, method, url, body) {
    const u = new URL(url, location.href);
    const p = u.pathname.replace(/^.*?\/api\//, "/api/");
    const qp = Object.fromEntries(u.searchParams);
    let m;
    if (method === "GET") {
      if (p === "/api/config") return json({ ...F.config, enableActions: true, version: F.config.version + " · demo" });
      if (p === "/api/namespaces") return json(F.namespaces);
      if (p === "/api/kinds") return json(F.kinds);
      if (p === "/api/metrics") return json(metrics(F));
      if (p === "/api/audit") return json(state.audit);
      if (p === "/api/llm/presets") return json(F.presets);
      if (p === "/api/llm/settings") return json(state.llm || F.settings);
      if (["/api/overview", "/api/pods", "/api/agents", "/api/findings", "/api/events", "/api/topology"].includes(p)) return json(snap(F, p));
      if (p === "/api/resources") return json(snap(F, `/api/resources?group=${qp.group || ""}&version=${qp.version}&resource=${qp.resource}`) || []);
      if (p === "/api/resource/yaml") {
        const k = `/api/resource/yaml?group=${qp.group || ""}&version=${qp.version}&resource=${qp.resource}&name=${qp.name}`;
        return text(snap(F, qp.clean === "true" ? k + "&clean=true" : k) || F.before[k] || `# ${qp.name}: not recorded in the demo`);
      }
      if ((m = p.match(/^\/api\/pods\/[^/]+\/([^/]+)\/logs$/))) {
        const pod = (snap(F, "/api/pods") || []).find((x) => x.name === m[1]) || F.before["/api/pods"].find((x) => x.name === m[1]);
        const c = qp.container || pod?.containers?.[0];
        return text(snap(F, `/api/logs/${m[1]}/${c}/${qp.previous === "true"}`) ?? F.before[`/api/logs/${m[1]}/${c}/${qp.previous === "true"}`] ?? "(no logs recorded)");
      }
      if ((m = p.match(/^\/api\/fix\/([^/]+)$/))) return json(fixStatus(F));
      if (p === "/api/helm/releases") return json({ releases: DEMO_HELM.map((r) => r.release), errors: [] });
      if ((m = p.match(/^\/api\/helm\/releases\/([^/]+)\/([^/]+)$/))) {
        const r = DEMO_HELM.find((x) => x.release.namespace === m[1] && x.release.name === m[2]);
        return r ? json(r) : json({ error: "no such release" }, 404);
      }
      if (p === "/api/gitops") return json(DEMO_GITOPS);
      if (p === "/api/studio") return json({ agentAPI: { installed: true, coreVersion: "v1beta1" }, installHint: "", templates: DEMO_TEMPLATES,
        isolation: { kind: "runc", kernelIsolated: false, message: "In your cluster KubeZilla picks gVisor or Kata when a RuntimeClass exists; everything else is locked down either way." },
        rules: DEMO_POLICY.sandboxes, defaultTTL: 60, maxTTL: 1440, canCreate: true, networkModes: ["none", "web", "open"],
        docker: { available: false, reason: "Docker Sandboxes (microVMs) appear here when you run kz dashboard on your own machine with the sbx CLI installed." } });
      if (p === "/api/studio/usage") return json({ rates: { cpuHour: 0.0316, memGiBHour: 0.0042, gpuHour: 2.48, currency: "USD" }, sandboxes: [], metrics: false });
      if (p === "/api/sbx") return json({ status: { available: false, reason: "Docker Sandboxes (microVMs) appear here when you run kz dashboard on your own machine with the sbx CLI installed." }, sandboxes: [] });
      if (p === "/api/audit/verify") return json({ ok: true, persistent: false, message: "The demo keeps its audit trail in memory." });
      if (p === "/api/governance") {
        const acts = { exec: true, apply: true, delete: true, scale: true, fix: true, "sandbox.create": true };
        return json({ policy: DEMO_POLICY, actions: acts, decisions: state.audit, audit: { entries: state.audit.length, denied: 0, failed: 0, persistent: false } });
      }

    }
    if (method === "POST") {
      if ((m = p.match(/^\/api\/pods\/[^/]+\/([^/]+)\/chat$/))) {
        await sleep(900);
        return json(chatReply(F.chat[m[1]] || F.chat[Object.keys(F.chat).find((k) => k.split("-")[0] === m[1].split("-")[0])], body.messages, m[1]));
      }
      if (p === "/api/chat") { await sleep(900); return json(chatReply(F.clusterChat, body.messages, "the cluster")); }
      if (p === "/api/diagnose") { await sleep(800); return json(F.diagnose); }
      if (p === "/api/fix/plan") {
        const target = body.name || "";
        if (state.phase === "before" && (target.startsWith("checkout") || target === F.fix.plan.deployment)) {
          return json({ ...F.fix.plan, id: "demo-" + Date.now(), created: new Date().toISOString(), state: "planned", events: [] });
        }
        return json({ plan: null, reason: state.phase === "after" ? "Nothing left to fix here — the checkout fix already verified. 🦖" : "No safe automatic fix matches this workload. Ask the pod in Chat for next steps." });
      }
      if ((m = p.match(/^\/api\/fix\/([^/]+)\/apply$/))) {
        state.fix = { job: { ...F.fix.plan, id: m[1] }, started: Date.now() };
        return json(fixStatus(F));
      }
      if (p === "/api/studio/sandboxes") {
        const r = studioPreview(body);
        if (!body.dryRun) audit("CreateSandbox (demo — nothing created)", `sandboxes ${r.namespace}/${r.name}`);
        return json(r);
      }
      if (p === "/api/apply") return json(applyYAML(body));
      if (p === "/api/namespaces") { audit("CreateNamespace (demo)", body.name); return json({ result: "created" }); }
      if ((m = p.match(/^\/api\/workloads\/([^/]+)\/([^/]+)\/([^/]+)\/(scale|restart)$/))) {
        audit(`${m[4] === "scale" ? "Scale→" + body.replicas : "RolloutRestart"} (demo)`, `${m[1]} ${m[2]}/${m[3]}`);
        return json({ result: m[4] === "scale" ? "scaled" : "restarted" });
      }
      if (p === "/api/resource/delete" || /\/delete$/.test(p)) { audit("Delete (demo — nothing deleted)", qp.name || p.split("/").slice(-2, -1)[0]); return json({ result: "deleted" }); }
      if (p === "/api/llm/settings") {
        state.llm = body.reset ? null : { configured: true, source: "dashboard", ...body, hasKey: !!body.apiKey, keyHint: body.apiKey ? "••••" + body.apiKey.slice(-4) : "", apiKey: undefined };
        return json(state.llm || F.settings);
      }
      if (p === "/api/llm/test") { await sleep(600); return json({ provider: "demo", model: (state.llm || F.settings).model || "demo", reply: "Hello from the KubeZilla demo! 🦖", latencyMs: 600 }); }
      if (p === "/api/llm/models") return json([F.settings.model || "docker.io/ai/qwen3:8B-Q4_K_M", "docker.io/ai/llama3.2:3B-Q4_K_M", "docker.io/ai/gemma3:latest"]);
    }
    return json({ error: "not available in the demo" }, 404);
  }

  window.fetch = async (input, init = {}) => {
    const url = typeof input === "string" ? input : input.url;
    if (!/\/api\//.test(url)) return realFetch(input, init);
    const F = await fixtures;
    let body = {};
    try { body = init.body ? JSON.parse(init.body) : {}; } catch (_) { /* not JSON */ }
    return route(F, (init.method || "GET").toUpperCase(), url, body);
  };

  // ---- simulated shell for the Terminal tab ----
  class DemoSocket {
    constructor(url) {
      this.readyState = 0;
      this.binaryType = "arraybuffer";
      const m = new URL(url.replace(/^ws/, "http")).pathname.match(/\/api\/pods\/([^/]+)\/([^/]+)\/exec/);
      this.ns = m ? decodeURIComponent(m[1]) : "shop";
      this.pod = m ? decodeURIComponent(m[2]) : "pod";
      this.line = "";
      setTimeout(() => {
        this.readyState = 1;
        this.onopen && this.onopen();
        this.out(`\x1b[90m# Simulated shell — this is the static demo. Install kz for a real terminal into your pods.\x1b[0m\r\n# Try: ls, hostname, ps, env, cat /etc/os-release, help\r\n`);
        this.prompt();
      }, 300);
    }
    out(s) { this.onmessage && this.onmessage({ data: s }); }
    prompt() { this.out(`\x1b[1;32mroot@${this.pod}\x1b[0m:/# `); }
    send(raw) {
      const msg = JSON.parse(raw);
      if (msg.type !== "stdin") return;
      for (const ch of msg.data) {
        if (ch === "\r") { this.out("\r\n"); this.run(this.line.trim()); this.line = ""; }
        else if (ch === "\x7f") { if (this.line) { this.line = this.line.slice(0, -1); this.out("\b \b"); } }
        else if (ch >= " ") { this.line += ch; this.out(ch); }
      }
    }
    run(cmd) {
      const agent = this.pod.startsWith("research-agent");
      const replies = {
        "": "",
        help: "Commands in the demo shell: ls, pwd, hostname, whoami, ps, env, uname -a, cat /etc/os-release, python3 --version, exit",
        ls: "bin   boot  dev  etc  home  lib  media  mnt  opt  proc  root  run  sbin  srv  sys  tmp  usr  var",
        pwd: "/", hostname: this.pod, whoami: "root",
        ps: agent ? "PID   USER     COMMAND\n    1 root     sleep infinity\n   14 root     bash" : "PID   USER     COMMAND\n    1 root     /app\n   12 root     sh",
        env: `HOSTNAME=${this.pod}\nKUBERNETES_SERVICE_HOST=10.96.0.1\nKUBERNETES_SERVICE_PORT=443\nPATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`,
        "uname -a": `Linux ${this.pod} 6.10.14-linuxkit #1 SMP aarch64 GNU/Linux`,
        "cat /etc/os-release": agent ? 'PRETTY_NAME="Debian GNU/Linux 13 (trixie)"\nNAME="Debian GNU/Linux"' : 'NAME="Alpine Linux"\nPRETTY_NAME="Alpine Linux v3.20"',
        "python3 --version": agent ? "Python 3.12.16" : "sh: python3: not found",
      };
      if (cmd === "exit") { this.out("logout\r\n"); this.close(); return; }
      const r = cmd in replies ? replies[cmd] : `sh: ${cmd.split(" ")[0]}: not available in the demo shell (type help)`;
      if (r) this.out(r.replace(/\n/g, "\r\n") + "\r\n");
      this.prompt();
    }
    close() {
      if (this.readyState === 3) return;
      this.readyState = 3;
      this.onclose && this.onclose({ reason: "demo session ended" });
    }
  }
  const RealWS = window.WebSocket;
  window.WebSocket = function (url, ...rest) {
    return /\/api\/pods\/.+\/exec/.test(url) ? new DemoSocket(url) : new RealWS(url, ...rest);
  };

  // ---- banner ----
  document.addEventListener("DOMContentLoaded", () => {
    const isWindows = /Windows/i.test(navigator.userAgent);
    const bar = document.createElement("div");
    bar.className = "demo-banner";
    bar.innerHTML = `<span><strong>🦖 Live demo</strong> · recorded from a real cluster · try <b>🛠 Fix it</b> on the failing checkout pod</span>
      <code title="Install kz${isWindows ? " (PowerShell)" : " (macOS / Linux)"}">${isWindows
        ? "irm https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.ps1 | iex"
        : "curl -fsSL https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.sh | sh"}</code>
      <a href="https://github.com/ajeetraina/kubezilla#-install" target="_blank" rel="noopener">${isWindows ? "macOS / Linux" : "Windows"}</a>
      <a href="https://github.com/ajeetraina/kubezilla" target="_blank" rel="noopener">GitHub ↗</a>`;
    document.body.prepend(bar);
  });
})();

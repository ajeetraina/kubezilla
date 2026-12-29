# KubeZilla MCP server

`kz mcp` lets the AI agent in your IDE or desktop app work on your cluster
through KubeZilla's guard rails, without being handed a kubeconfig. The agent can
see what is broken, ask why, read the logs, and propose a fix. Only a human can
apply that fix.

```
 agent (Claude Desktop · Cursor · VS Code · …)
   │  MCP (stdio or streamable HTTP)
   ▼
 kz mcp ── guard ── audit log
   │  read-only tools                propose_fix
   ▼                                   │ typed plan, stored locally (30 min)
 cluster ◄──────────────────────────── kz fix apply <plan-id>   ← you
            short-lived ServiceAccount, verify, auto-rollback
```

## Tools

| Tool | What it returns | Changes the cluster? |
|---|---|---|
| `list_findings(namespace)` | Problems found by KubeZilla's analyzers (pods, deployments, events), most severe first. | No |
| `diagnose(kind, namespace, name)` | Findings for one Pod or Deployment plus a root cause from your configured model. | No |
| `pod_logs(namespace, name, container, tail, previous)` | The newest log lines: 200 by default, at most 2000 lines and 64 KiB. | No |
| `list_sandboxes(namespace)` | Agent Sandbox sandboxes with readiness and isolation runtime. | No |
| `propose_fix(kind, namespace, name)` | A typed plan: strategy, patch, rollback, the exact RBAC it needs, risk, how it is verified, and a **plan ID**. | **No** |

No tool applies anything. `propose_fix` writes the plan to
`<config dir>/kubezilla/plans/<id>.json` (mode 0600). The config dir is
`~/Library/Application Support` on macOS, `~/.config` on Linux and
`%AppData%` on Windows.

## Approving a fix

The agent gives you a plan ID. You review the plan and apply it:

```bash
kz fix list                    # pending plans
kz fix apply 3f9c1a2b7d4e8f60  # shows the plan, asks [y/N], then applies
```

`kz fix apply` runs the plan exactly like `kz demo`:

1. It mints a throwaway ServiceAccount that can do only what the plan declares,
   for example `get+patch deployments/web`.
2. It applies the plan with that token and proves the same token is refused
   anything else.
3. It waits for the rollout to complete and stay healthy, and rolls back
   automatically if it does not.
4. It revokes the identity.

Each plan works once and expires 30 minutes after it was proposed. After that
the cluster may have changed, so ask the agent to propose it again. Pass
`--yes` to approve without the prompt, for example in a script you trust.

## Setup

Install `kz` ([install steps](../README.md#-install)) and make sure
`kz analyze` works with your current kubeconfig context. The MCP server uses
the same credentials as `kubectl`.

Desktop apps often start with a short `PATH`. If the client cannot find `kz`,
use its absolute path (run `which kz`).

### Claude Desktop

Settings → Developer → Edit Config (`claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "kubezilla": {
      "command": "kz",
      "args": ["mcp"],
      "env": { "ANTHROPIC_API_KEY": "sk-ant-..." }
    }
  }
}
```

`env` is optional. It configures the model `diagnose` uses. Every other tool
works without a model.

### Cursor

`~/.cursor/mcp.json` (global) or `.cursor/mcp.json` (per project):

```json
{
  "mcpServers": {
    "kubezilla": {
      "command": "kz",
      "args": ["mcp"]
    }
  }
}
```

### VS Code

`.vscode/mcp.json` in the workspace, or **MCP: Add Server** from the command
palette:

```json
{
  "servers": {
    "kubezilla": {
      "type": "stdio",
      "command": "kz",
      "args": ["mcp"]
    }
  }
}
```

### Claude Code

```bash
claude mcp add kubezilla -- kz mcp
```

### Other clients and options

Every client takes the same command, `kz mcp`, and the usual flags work:

```json
"args": ["mcp", "--kubeconfig", "/path/to/kubeconfig", "--provider", "openai", "--model", "ai/qwen3"]
```

## Streamable HTTP

For clients that connect by URL, or to share one server across clients:

```bash
kz mcp --http 127.0.0.1:7979
```

```json
{ "servers": { "kubezilla": { "type": "http", "url": "http://127.0.0.1:7979/" } } }
```

The server binds only to loopback. It refuses requests whose `Host` is not a
loopback name, which blocks DNS rebinding, and requests whose browser `Origin`
does not match. A non-loopback address requires `--allow-remote`. The server
has no login, so anyone who can reach it reads the cluster with your
credentials. Use it only on a network you trust.

## Audit log

Every tool call appends one JSON line to
`<config dir>/kubezilla/mcp-audit.jsonl` (mode 0600). Change the path with
`--audit-log`. `kz fix apply` writes to the same file, and the plan ID links a
proposal to its outcome:

```json
{"time":"…","tool":"propose_fix","args":{"kind":"Deployment","name":"web","namespace":"shop"},"status":"ok","durationMs":4,"planId":"b2c018a2d66d5190"}
{"time":"…","tool":"kz fix apply","args":{"deployment":"web","namespace":"shop","strategy":"image-pull-rollback"},"status":"verified","durationMs":32206,"planId":"b2c018a2d66d5190"}
```

Status is `ok`, `error` or `denied` for tool calls, and `verified`,
`rolled-back` or `failed` for applies. Arguments whose names look like
credentials are redacted.

## Governance hook

Every call first passes a `Guard`
(`internal/mcpserver/guard.go`):

```go
type Guard interface {
    Allow(tool string, args map[string]any) error
}
```

The default allows everything, since the tools only read or propose. A policy
such as namespace allow-lists, tool deny-lists or change windows plugs in
here. A refused call returns the reason to the agent and is logged as `denied`.

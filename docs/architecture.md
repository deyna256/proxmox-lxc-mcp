# Architecture

One Go binary uses the [Go MCP SDK](https://github.com/modelcontextprotocol/go-sdk)
and [proxmox-apiclient-go](https://github.com/fivetwenty-io/proxmox-apiclient-go)
(v3 module). The initial target is Proxmox VE 9.x. Check capabilities per
node. Generated API coverage alone does not establish runtime compatibility.

## Code layout

- `main.go` keeps the root command installable and passes the build version to the server.
- `internal/server` handles commands, transports and LXC operations.
  Start with `run.go` for command dispatch, `server.go` for tool registration
  and `write.go` for execution and verification.
- `internal/proxmox` reads nodes, storage, bridges and pools within the
  allowed scope. It checks available capacity for placement. The server
  adds connection and preset names to the MCP response.
- `internal/policy` checks proposed changes against the caller's permissions
  and resource limits. It receives a plan and rules without API credentials.
- `internal/editor` previews and saves MCP entries for VS Code and Cursor.
  It receives the client entry without the server configuration.
- `internal/schema` is a separate command for comparing upstream API definitions.

## Request path

1. Authenticate the caller and resolve a connection visible to that caller.
2. Validate the action and inputs. Query only the inventory needed to resolve
   references. Filter inaccessible objects before matching or counting them.
3. Build a plan from current and pending state. Check every affected resource,
   including source and destination storage, against the effective policy.
4. Return the plan for a preview. Otherwise collect required approvals, then
   recheck the caller, target and plan. Reject stale decisions. Use Proxmox
   configuration digests for conditional updates where supported.
5. Execute through the API adapter, observe tasks and verify the outcome.
   Return a sanitized result and record the audit event.

Keep protocol mapping in handlers, decisions in plain Go and generated types
inside the adapter. Use bounded concurrency and propagate deadlines. Never
fall back to host SSH, shell commands or direct filesystem access to guests.

## Transports and identity

Stdio uses one local identity. Reserve stdout for MCP. Streamable HTTP binds
to loopback by default. Validate Origin and require TLS for external access.
For a private deployment, configure a separate high-entropy bearer credential
per client. This mode requires clients that support configured headers. It
does not provide OAuth discovery or an authorization server.

The following fragment replaces the transport in the [example](../SPEC.md)
and adds two clients.

```yaml
transport: http
http:
  listen: "127.0.0.1:8080"
  clients:
    observer:
      token: "${OBSERVER_TOKEN}"
      mode: readonly
      connections: [lab]
    operator:
      token: "${OPERATOR_TOKEN}"
      mode: safe
      connections: [lab]
      nodes: [pve1]
```

Start with `serve --config config.yaml` and connect to
`http://127.0.0.1:8080/mcp`. Use a native client that supports stateful
Streamable HTTP (MCP 2025-11-25). Requests with an Origin header are
rejected. Send exactly one `Authorization: Bearer <token>` header on every
request. Generate a unique random token for each client, for example with
`openssl rand -hex 32`. Accepted tokens contain 32–256 ASCII letters,
digits or `._~-`. The client name appears in audit events.

For HTTPS set both `http.tls_cert` and `http.tls_key` to PEM file paths.
A non-loopback listen IP requires HTTPS. The server does not accept
hostnames in `listen`. Keep cleartext loopback listeners private.

Each client defaults to readonly. Enable writes at both the top level and
the client level. Omitted allowlists inherit access, including all configured
connections. Use `connections`, `nodes`, `storages`, `bridges` and `pools`
to narrow access. Empty lists deny all entries. Clients can also restrict
`limits` and `allow_privileged`, add `protected_vmids`, `disabled_tools` and
`confirm_actions`, or set `auto_download: false` as a default. A request
can override the download default. Disable the download action to forbid it.

Idle sessions expire after 30 minutes. Approvals belong to a single
session. See [task visibility](tools.md#results) for polling after reconnecting.

Reject missing, duplicate or invalid credentials. Keep client credentials
separate from upstream tokens. Never forward a client token to Proxmox.
Use the least permissive mode and intersect allowlists across server,
connection and client. Combine denials and required approvals. Apply the
lowest resource ceiling. Hide unavailable tools and restrict grouped actions
in discovery. Enforce the same checks on direct calls and task lookups.

## Approval flow

Use negotiated MCP elicitation to show the exact target, change and
consequences. Bind approval to one caller and one plan for one invocation.
Refusal, cancellation or missing client support prevents execution.
A tool argument such as `confirm: true` cannot authorize a change.

For stdio, the caller is the local session. The write adapter builds a
read-only plan with every affected resource, a summary of each step,
resulting allocations and a configuration digest where supported. The
adapter must submit the checked digest with conditional API calls.
A preview returns the steps and approval requirement without prompting.

Older clients use form elicitation within the call. Starting with protocol
2026-07-28 the server returns an input request. Its random reference is
single-use, expires after five minutes and is bound to the session,
connection, tool, arguments and plan. The server holds up to 128 outstanding
references in memory. Restarting invalidates them. The server rebuilds
the plan and rechecks policy before applying it. A stale plan requires a
fresh invocation.

## Recovery

Proxmox owns inventory and tasks. No database, job queue or server-side
idempotency keys are required. Track the connection, node and native UPID
for each accepted asynchronous step. A timeout ends observation only.
A disconnect can leave an operation running.

After a lost response, inspect inventory and task history before attempting
another write. Report unknown outcomes honestly. Never retry a write
automatically. If cloning completes after the wait expires, polling reports
the clone outcome only. The client must inspect the new container and
request any remaining settings or start operation separately.

## Audit

Write JSON events for mutations, denials and outcomes to stderr or a
configured file. Include time, caller, connection, target, action, decision
and task reference when available. Distinguish previews from writes.
The `actions` array describes the plan. Each submission and outcome also
identifies the current `action` and one-based `step`. A completed step
requires readback. A later failure leaves the operation partial.
Exclude tokens, headers, keys, raw payloads and private task logs.

If the authorization event cannot be recorded, the adapter must not
submit the operation. After recording it, the server checks cancellation
and connection policy again. If the final audit event fails after submission,
the response keeps the operation status and any task ID and adds a warning.
An uncertain outcome also sets MCP `isError`. Inspect the task or resource
before considering another submission.

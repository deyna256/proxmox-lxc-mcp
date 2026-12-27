# Public contracts and upgrades

The v1 contract is frozen against [v0.1.0](https://github.com/deyna256/proxmox-lxc-mcp/releases/tag/v0.1.0),
the only published release at review time. This defines the compatibility
target for v1.0.0. It does not announce a release.

## Compatibility matrix

| Surface | Verified scope | Limits |
| --- | --- | --- |
| v0.1.0 to current source | Linux amd64 executable, same stdio YAML, all 14 input and output schemas, Go SDK calls | No key or argument renames required |
| Current source | Go MCP SDK v1.9.1 and Inspector 2.21.0 over stdio and Streamable HTTP | Local HTTPS fixture. Inspector warns about nullable fields |
| Proxmox VE 9.x | [Single-node 9.3.1 checks](verification.md#tested-scope), directory storage, Debian 13 | Other versions and storage need verification. No live cross-node coverage |
| Proxmox VE 8 and older | Unsupported | No compatibility guarantee |
| Distribution | [Native archives](setup.md#installation-options) and Linux amd64 OCI image | [Registry deferred](registry.md). Cross-compilation alone does not verify upgrades |

The review covered project issues and recorded tests. No independent user
migration reports were available. Delayed inventory after a clone and
[failed start tasks](comparison.md) show why submission, completion and
verification must remain distinct. Keep grouped inspection and check the
final state even when a task succeeds. The [client checks](verification.md#client-compatibility)
found schema portability warnings, so test clients that reject nullable
types before deployment.

## Upgrade from v0.1.0

1. Save the old executable, configuration and client entry. Finish
   outstanding operations first. An HTTP server restart loses the caller's
   task history. Record task IDs and check unresolved tasks in Proxmox.
2. Stage the replacement alongside the old binary. Keep the existing
   environment and paths. For example, with the replacement named
   `proxmox-lxc-mcp-next`, run the same read-only checks.

   ```sh
   ./proxmox-lxc-mcp doctor --config /absolute/path/config.yaml
   ./proxmox-lxc-mcp-next doctor --config /absolute/path/config.yaml
   ```

   For environment-only stdio, omit both `--config` arguments and keep
   `PROXMOX_URL` and `PROXMOX_TOKEN`. Compare visible nodes and grants.
   For HTTP, keep the listener, TLS files and client tokens. Stop the old
   listener before starting its replacement.
3. Switch the executable, restart the client and refresh `tools/list`.
   Compare the same role and connection. If several connections are visible,
   include `connection` in each request. For example, reuse
   `lxc_list` with `{"limit":10}`, then `lxc_get` with `{"id":220}`
   if 220 is visible. With write access, preview an update using
   `{"id":220,"memory":2048,"dry_run":true}`. Check the target, units and
   approval requirements. Do not remove `dry_run` during verification.
4. If checks differ unexpectedly, stop the replacement, restore the saved
   files and reconnect. Rolling back the executable cannot undo cluster
   changes. Inspect state before resuming work.

## Stable surface

- Tool names, grouped actions, input and structured output fields, types,
  required fields and units follow the [tool reference](tools.md).
  Discovery depends on role and policy. A read-only stdio connection
  exposes 13 tools by default. A read-only HTTP caller also loses
  `task_get`. A full connection with no disabled tools exposes 18.
- Keep the [configuration keys and defaults](../SPEC.md), CLI commands,
  environment variables, [client scope rules](architecture.md#transports-and-identity)
  and approval behaviour. Omitted allowlists inherit visibility. Empty
  lists deny all. Explicit YAML replaces the implicit connection.
- Use `isError`, structured `status` and optional `code` for decisions.
  `preview`, `running` and `completed` are distinct non-error outcomes.
  `failed`, `partial` and `unknown` set `isError`. A later failed step can
  return `partial` with the original code. Validation, access and transport
  errors may have no structured result. Never parse human messages or
  assume an unrecognized outcome means a write succeeded.

| Structured code | Meaning and recovery |
| --- | --- |
| `invalid_task` | Submitted task reference cannot be verified. Inspect Proxmox directly. |
| `task_unavailable` | Waiting could not read a reliable task record. Check the task and guest. |
| `missing_exit_status` | A stopped task has no reliable exit status. Verify the resource. |
| `task_failed` | Proxmox reported failure. Inspect the task before retrying. |
| `step_not_started` | A later step was blocked. Review policy, audit and remaining steps. |
| `submission_unknown` | The write may have reached Proxmox. Check state before any retry. |
| `verification_pending` | No task ID and no verified inventory result. Recheck inventory. |
| `verification_failed` | A completed step could not be verified. Inspect effective and pending state. |

## Additive monitoring tools

The next minor release adds four [monitoring tools](metrics.md). All 14
historical tool schemas remain checked against the unchanged v0.1.0 fixture.
Clients can keep their existing calls; refresh discovery to use the new tools.
No configuration migration is required. Node monitoring needs `Sys.Audit`
on the permitted node; LXC monitoring uses existing `VM.Audit` grants.

## Versioning and regression checks

Before 1.0, document incompatible changes in a minor release with migration
steps. Preserve compatibility in patches. The following rules apply from 1.0.

- **Patch** releases fix defects without changing the contract.
- **Minor** releases may add tools, optional inputs with compatible defaults,
  or new codes with compatible recovery behaviour. Existing calls must
  still produce results valid under the old schemas. All 14 v0.1.0 output
  schemas reject extra top-level properties. Return new top-level fields
  only when a client opts in through a new input or tool.
- **Major** releases are required to remove or rename public fields, tools,
  actions or codes, require new inputs, narrow valid values, or change units,
  defaults, status meanings or access semantics. Returning extra fields
  that break existing validators also requires a major release. Document replacements and
  migration examples before removal.

Descriptions, diagnostic wording, JSON object order and internal Go types
are outside the contract. The [schema snapshot](../internal/server/testdata/v0.1.0/tools.json)
records `inputSchema` and `outputSchema` by tool name from the checksum-verified
v0.1.0 stdio binary using this [synthetic configuration](../internal/server/testdata/v0.1.0/config.yaml).
It includes descriptions so even wording changes trigger review.

To reproduce the snapshot, launch the release with `serve --config` and
the linked YAML, setting `PVE_LAB_TOKEN` to `test@pve!id=fixture`.
Initialize an MCP stdio session, send `notifications/initialized`, then
call `tools/list`. Index the returned tools by name and retain just
`inputSchema` and `outputSchema` in each entry. Compare parsed JSON.
Discovery requires no Proxmox access. Never reuse this full-mode test
configuration with real credentials.

Run `just ci` for offline regression checks and [repeat the client suite](verification.md#client-compatibility)
for release candidates. The Go SDK exercised all 14 tools on both the
released stdio binary and the development build against simulated Proxmox.
Keep the historical fixture intact. Review any difference against the
versioning policy and explicitly test backwards compatibility before
accepting an extension.

# MCP tool reference

Planned contract for the first release. See the [specification](../SPEC.md)
for units, defaults and approval rules.

## Shared inputs

- Supply `connection` if more than one connection is visible. Use `node`
  to narrow the search. Never select the first of several matches.
- For an existing container, supply exactly one of integer `id` or exact
  hostname `name`. Return visible candidates for an ambiguous name.
  Wildcards are confined to list filters. Each write targets one object.
- Grouped tools require `action`. Reject unknown fields and fields that
  belong to another action. Discovery annotations reflect the most
  destructive available action. Annotations never grant permission.
- Lists accept `limit` (default 50, maximum 200) and zero-based `offset`.
  Filter before paging and sort by stable resource identifiers. Return
  `items` and `next_offset` when more results exist.
- `detail` defaults to `compact`. Use `full` for additional data or
  `fields` for an explicit list of data fields overriding detail.
  Always preserve status, identity, warnings and recovery information.
- Writes accept `dry_run` (default false). A preview checks policy and
  returns proposed steps, changes and required approvals without writes,
  downloads, ID reservations or prompts.
- For asynchronous operations, `wait` defaults to true and `timeout` to
  30 seconds for the whole call. With `wait: false`, return after submission
  of the first asynchronous step.

## Inventory and lifecycle

| Tool | Inputs and behaviour | Result data |
| --- | --- | --- |
| `cluster_info` | Optional node. Discover eligible placement options. | Nodes, capacity, storage content types, bridges, pools, presets and capabilities |
| `lxc_list` | Optional name pattern, node, pool, status and tag filters | ID, name, node, status and resource allocation |
| `lxc_get` | Existing target | Runtime status, current configuration and pending changes |
| `lxc_create` | New hostname and one resolved source. Optional vmid, preset, pool, storage, template_storage, cores, memory, swap, disk, networks, start, onboot and unprivileged. Images accept ssh_public_keys and auto_download. Templates accept clone_mode of full or linked. | Resolved source, ID, placement and observed state |
| `lxc_update` | Existing target and at least one of hostname, cores, memory, swap, onboot, description or tags. Omitted values remain unchanged. | Applied and pending changes, restart requirement |
| `lxc_power` | Target and action start, shutdown, stop or restart. Shutdown is graceful. Stop is explicit and immediate. | Previous and observed power state |
| `lxc_migrate` | Target and target_node in the same cluster. Optional target_storage. Running guests require explicit restart=true and a downtime warning. | Source, destination and final state |
| `lxc_delete` | Stopped target only. Reject running containers. Preserve separate backups. | Removed ID and verification result |
| `task_get` | Connection, node and task_id from a previous call. Read only. | Native task state, exit status when known and sanitized error on failure |

## Storage and networking

**`lxc_disk`** requires a target. Use `list` for managed volumes and mount
paths. Use `add` with storage, absolute guest path and size. Use `resize`
with disk identifier (rootfs or mpN) and a larger absolute size. Use `move`
with disk and target_storage. Use `detach` for a non-root mount and `delete`
only for an explicitly identified unused volume. Return changed volume
identifiers and any retained storage. Reject host bind mounts and devices.

**`lxc_network`** requires a target. Use `list` to read interfaces. Creation
and network writes use a `networks` array. Each entry has an interface
identifier such as `net0`. Use `add` with a new interface and bridge,
`update` with an existing interface and changed fields, or `remove` with
only the interface identifier. Accept guest name, bridge, IPv4 and IPv6
addresses with gateways, VLAN tag, MTU, MAC, firewall flag and rate limit.
Preserve omitted settings on update. Return applied and pending interfaces.

## Recovery and images

| Tool | Action | Required inputs and outcome |
| --- | --- | --- |
| `lxc_snapshot` | list | Target. Return snapshot names, parents and timestamps. |
| | create, rollback, delete | Target and snapshot name in `snapshot`. Check storage support and dependencies. Report state loss before rollback. Never create an implicit snapshot. |
| `lxc_backup` | list | Scope by storage or target. Return permitted backup volume IDs and dates. |
| | create | Target and storage. Default to snapshot mode and zstd compression. Show excluded volumes and reject unsupported modes. Return backup volume ID. |
| | restore | Backup volume ID in `backup` and destination storage. Allocate a new ID by default or use a free vmid. Replacing a stopped target requires explicit vmid and overwrite=true. Return restored ID. |
| | delete | Exact backup volume ID in `backup`. Verify removal. |
| `lxc_template` | list, available | List local images and container templates, or official catalogue images respectively. Return source type and exact reference. |
| | download, delete | Image and storage. Download an official image or remove an exact local image. Return volume ID. |
| | convert | Stopped container target. Check dependencies and report loss of normal start capability. Return template ID. |

## Results

Declare an MCP `outputSchema` and return matching `structuredContent` with
a compatible text representation. Omit nulls and secrets. Use `preview`,
`completed`, `running`, `partial`, `unknown` or `failed` as status.
Set MCP `isError` on execution failures, partial failures and unknown
outcomes. Include a stable error code, message and safe next step. A running
task is not a failure. Never equate task submission with success.

An example `lxc_create` request using the dev preset follows.

```json
{"connection":"lab","hostname":"demo","preset":"dev","dry_run":true}
```

Example structured result when the image is missing.

```json
{"status":"preview","connection":"lab","node":"pve1","steps":["download","create","start"],"approvals":["lxc_create"]}
```

After approval on a live call, a timeout during creation might return the
following result. The task identifier is illustrative.

```json
{"status":"running","connection":"lab","node":"pve1","id":220,"task_id":"UPID:pve1:…","remaining_steps":["start"]}
```

Pass the complete identifier unchanged to `task_get`.

```json
{"connection":"lab","node":"pve1","task_id":"UPID:pve1:…"}
```

Check `lxc_get` before requesting any remaining steps. Polling does not
resume the workflow. See [recovery](architecture.md#recovery).

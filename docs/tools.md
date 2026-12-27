# MCP tool reference

See the [specification](../SPEC.md) for units, defaults and approval rules
and the [compatibility guide](compatibility.md#stable-surface) for error codes.

## Shared inputs

- Supply `connection` if more than one connection is visible. Use `node`
  to narrow the search. Never select the first of several matches.
- For an existing container, supply exactly one of integer `id` or exact
  hostname `name`. Return visible candidates for an ambiguous name.
  Wildcards are confined to list filters. Each write targets one object.
- Grouped tools require `action`. Reject unknown fields and fields that
  belong to another action. Discovery annotations reflect the most
  destructive available action. Annotations never grant permission.
- Container, snapshot, template and backup lists accept `limit` (default 50, maximum 200) and zero-based `offset`.
  Filter before paging and sort by stable resource identifiers. Return
  `items` and `next_offset` when more results exist.
- For `lxc_list` and `lxc_get`, `detail` defaults to `compact`. Use `full` for additional data or
  `fields` for an explicit list of data fields overriding detail.
  Always preserve status, identity, warnings and recovery information.
- Writes accept `dry_run` (default false). A preview checks policy and
  returns proposed steps, changes and required approvals without writes,
  downloads, ID reservations or prompts.
- For asynchronous operations, `wait` defaults to true and `timeout` to
  30 seconds for the whole call (range 1–3600 seconds). With `wait: false`, return after submission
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

## Monitoring

| Tool | Inputs | Result |
| --- | --- | --- |
| `node_status` | Optional exact node; resolve one visible online node | Current CPU, RAM and root filesystem usage separately from capacity |
| `node_metrics` | Optional node, timeframe, cf, limit and offset | Bounded CPU, RAM, root filesystem and network RRD history |
| `lxc_status` | Existing target (id or name, optional node) | Current usage, capacity, power state and cumulative IO counters |
| `lxc_metrics` | Existing target, timeframe, cf, limit and offset | Bounded CPU, RAM, root disk and IO RRD history |

All four are read-only. See [monitoring semantics](metrics.md) for permissions,
examples, time and units, gaps, consolidation, pagination and backend limits.
Monitoring inputs do not accept `detail`, `fields` or `dry_run`.

## Migration

Use `lxc_migrate` for one container outside HA management. Select a
different online node in the same cluster. For example, preview a move
of a running guest with local disks on two storage systems.

```json
{
  "id": 220,
  "target_node": "pve2",
  "target_storage": "ssd:fast,data:bulk",
  "restart": true,
  "dry_run": true
}
```

Omit `target_storage` to preserve storage names. A single storage ID
selects a destination for all local volumes. In a comma-separated mapping,
unlisted storage names are preserved. Shared volumes stay in place and
must be accessible on both nodes. Local linked clones are unsupported.
Local snapshots require matching ZFS pool or Btrfs storage types.
The server checks Proxmox migration eligibility, CPU and memory,
destination bridges, volume ownership on local storage and aggregate
disk space. Detached and snapshot-only volumes count toward the disk limit.

Safe mode requires approval. A stopped guest stays stopped. Running
guests require `restart: true`. Expect downtime while Proxmox shuts down
the guest, applies pending changes, moves its data and restarts it.
Avoid concurrent changes because Proxmox does not accept a migration
configuration digest.

The result keeps the source in `node` and the requested destination in
`target_node`. Check `observed_node` and `observed_state` after completion.
A timeout only stops waiting. Follow the returned `task_id` on the source
node with `task_get`, then use `lxc_get` by ID without a node filter to
confirm the current placement before retrying.

## Power and deletion

These operations require an unlocked, non-template guest outside HA
management. The server reads live power state and checks the plan again
after approval. Proxmox does not accept a configuration digest for these
operations. Avoid concurrent changes or VMID reuse during a write.

| Tool or action | Required state | Effect |
| --- | --- | --- |
| `lxc_power.start` | stopped | Start the guest |
| `lxc_power.shutdown` | running | Request a graceful shutdown without a forced fallback |
| `lxc_power.stop` | running | Stop immediately, risking unsaved data |
| `lxc_power.restart` | running | Request one native reboot with downtime |
| `lxc_delete` | stopped | Remove the guest and its managed disks, preserving independent backups |

Pass `action` to `lxc_power` only. In safe mode all except start require
approval. A timeout ends the MCP wait. It never submits a second action.
Check `task_get` and `lxc_get` before deciding how to proceed.

Power results include `previous_state` and, after readback, `observed_state`.
Deletion checks both configured VMID protection and Proxmox deletion
protection. The server checks storage permissions for referenced detached
disks too. It requests neither force nor purge. A completed deletion reports
`removed: true` only after Proxmox confirms that the exact ID is free.
If verification fails, inspect the guest before retrying.

## Creating containers

Use `os` with an alias such as `debian-13` (standard amd64 image), an
archive filename, or a full image volume ID.
An alias must match a single image. Missing images can be downloaded
through Proxmox from its official catalogue. The catalogue may omit
archive sizes, so root storage is checked again after a download.

Arguments override a named preset, then connection `defaults`, top-level
`defaults` and the [built-in defaults](../SPEC.md#creation). A connection's
`auto_download` sets the default for requests. Use `disabled_tools:
[lxc_template.download]` to forbid downloads. A preview never reserves
a VMID or downloads an archive.

Pass one OpenSSH public key per entry in `ssh_public_keys`. To override
DHCP, set `networks`, for example
`[{"id":"net0","bridge":"vmbr0","ip":"192.0.2.10/24","gw":"192.0.2.1"}]`.
Use an empty array for no interfaces. The result includes the plan and
the last verified container state in `observed` when available.

## Cloning templates

Supply `template` as a decimal VMID string or an exact hostname of one
visible, stopped LXC template. An explicit source replaces the preset
source. Supplying both `template` and `os` in one request is invalid.

```json
{"hostname":"build-1","template":"debian-base","memory":2048,"disk":24,"start":false,"dry_run":true}
```

The clone stays on the source node. Full clones can use a different
`storage`. Linked clones require `clone_mode: "linked"`, inherit storage
and depend on the template. Both retain networking and privilege mode.
Omit SSH keys, networks and image download options. Ensure inherited
static addresses are appropriate before starting the clone.

The server checks inherited and resulting allocations. Unspecified
resources stay unchanged. Overrides apply to the verified new guest
before start. The root disk may only grow. If a call stops after clone
submission, the task references the source template and the result
`id` identifies the new guest. Check that ID before requesting any
remaining steps.

## Reading containers

Both LXC reads apply the selected connection's node and pool allowlists
before matching. A restricted pool list excludes guests without a pool.
IDs, names, nodes and runtime status are always included for returned guests.

### lxc_list

Use a case-sensitive hostname glob and exact node, pool, status and tag
filters. Results are ordered by ascending numeric VMID. Pass the returned
`next_offset` as `offset` with the same filters to read the next page.
Each call uses a fresh inventory.

```json
{"connection":"lab","name":"dev-*","tag":"ci","limit":10,"fields":["cores","memory_bytes"]}
```

Compact results include reported allocations in `cores`, `memory_bytes`
and `disk_bytes`. Full results also include `pool` and `tags` when present.
Use `fields` to select individual fields, or an empty array for identity
and status only.

### lxc_get

Supply an ID or an exact hostname. Ambiguous names return an error with
visible IDs and nodes. The server verifies runtime state directly on the
selected node. The same allocation fields appear under `container`.
For CPU, memory and disk, node values take precedence. If the node omits
a value, the server uses the cluster inventory for that field.

```json
{"connection":"lab","name":"dev-api","node":"pve1","fields":["current","pending"]}
```

Both detail levels include `current` and `pending` by default. Values are
strings as reported by Proxmox, with memory and swap in MiB. Selecting
`pending` includes `pending_delete` when settings are marked for removal.
For example, the following guest still has 512 MiB of configured memory.

```json
{
  "status": "completed",
  "connection": "lab",
  "container": {"id": 220, "name": "dev-api", "node": "pve1", "status": "running"},
  "current": {"memory": "512", "swap": "128"},
  "pending": {"memory": "1024"},
  "pending_delete": ["swap"]
}
```

The configuration view covers hostname, cores, CPU limits and weights,
memory, swap, onboot, unprivileged mode, architecture, OS type, protection
and tags. Other values, including raw mount and network settings, are
withheld. If any withheld setting has a pending change, the response
includes `other_pending: true` when pending data is requested.

## Resource changes

`lxc_update` accepts a target and one or more settings. Send only fields
that should change. Use MiB for `memory` and `swap`, a boolean for `onboot`
and an array of strings for `tags`. The server compares the current and
pending configuration, then submits the checked configuration digest.
If it changed, inspect the guest again before retrying.

```json
{"id":220,"memory":2048,"swap":0,"onboot":false}
```

In safe mode, reducing CPU, memory or swap and growing a disk require
approval. After verification, inspect `observed.current`, `observed.pending`
and `restart_required`. The flag covers all pending settings on a running
container, including pre-existing changes. The server never restarts it
to apply changes.

## Storage and networking

### lxc_disk

Use `{"id":220,"action":"list"}` to see managed volumes in `disks`.
Each entry includes a slot (`disk`), storage and `volume_id`. Attached
volumes also have `mount_path` and `size_bytes`. Host bind mounts and
devices are unsupported. Resolve pending disk changes before writing.

| Action | Additional inputs | Effect |
| --- | --- | --- |
| `add` | `storage`, `mount_path`, `size` | Allocate a new mpN at an unused absolute guest path. |
| `resize` | `disk`, `size` | Grow rootfs or mpN to the requested total size. |
| `move` | `disk`, `target_storage` | Copy rootfs or mpN to another storage. Retain the source as unusedN. |
| `detach` | `disk` | Remove an mpN mount and keep the volume as unusedN. |
| `delete` | `disk`, `volume_id` | Permanently remove only the specified unusedN volume. |

Sizes are in GiB. Safe mode requires approval for all disk writes except
add. Move, detach and delete require a stopped, unprotected guest. The
storage inventory must confirm ownership and size. Retained volumes count
toward the disk limit. A pending addition appears in `pending_disks` with
`restart_required: true`.

```json
{"id":220,"action":"add","storage":"ssd","mount_path":"/data","size":8}
```

After a move or detach, inspect `disks` for the retained volume. A failed
move includes the current mapping when readable within the deadline. Check
it before retrying. To preview permanent removal, copy both identifiers
from the same unused entry. A reused slot with another volume is rejected.

```json
{"id":220,"action":"delete","disk":"unused0","volume_id":"ssd:subvol-220-disk-1","dry_run":true}
```

### lxc_network

Call `lxc_network` with `{"action":"list","id":220}` to read applied
`networks`, changed or newly pending `pending_networks` and interface IDs
in `pending_network_removals`. Only permitted bridges are visible.

Writes accept the same `networks` array as creation. Each entry targets
a unique slot from `net0` to `net31`. A batch uses one configuration digest
and one update. Safe mode asks for approval before any network change.

- `add` requires a new ID and an active allowed bridge. The default guest
  name is `ethN`.
- `update` merges supplied fields into the pending configuration. Omitted
  fields and additional Proxmox options are preserved. A preview includes
  public settings carried forward from earlier pending edits.
- `remove` accepts only IDs. Resolve pending additions or removals on the
  affected slots first.

Use `name`, `bridge`, IPv4 `ip` and `gw`, IPv6 `ip6` and `gw6`, VLAN
`tag` (1–4094), `mtu` (64–65535), unicast `mac`, boolean `firewall` and
nonnegative `rate`. Addresses accept CIDR, `dhcp` or `manual`. IPv6 also
accepts `auto`. Gateways must match the address family.

```json
{"action":"update","id":220,"networks":[{"id":"net0","firewall":true}],"dry_run":true}
```

Check the returned interfaces and `restart_required`. The server never
restarts a container to apply network settings. If readback differs from
the requested result, inspect the partial result before retrying.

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

### lxc_snapshot

List named snapshots with `{"action":"list","id":220}`. Results are sorted
by name and omit the synthetic current state. Pass `next_offset` as
`offset` for the next page. The default limit is 50, maximum 200.

Create with `{"action":"create","id":220,"snapshot":"before-upgrade"}`.
Use 2 to 40 ASCII letters, digits, underscores or hyphens, starting with
a letter. Proxmox reserves `current` and `vzdump`.

Preview rollback with
`{"action":"rollback","id":220,"snapshot":"before-upgrade","dry_run":true}`.
Rollback discards subsequent disk and configuration changes and leaves
the container stopped. Stop the container first and ensure it is outside
HA management. No extra snapshot is created. Use `delete` to remove only
the named snapshot. Both actions require a snapshot without children and
approval in safe mode. Avoid concurrent changes during execution. Proxmox
does not accept an atomic digest check on snapshot writes.

### lxc_backup

List by container with `{"action":"list","id":220}` or by archive storage
with `{"action":"list","node":"a","storage":"vault"}`. Specify the node
when multiple nodes are eligible and no target identifies one. Results
include file-based LXC archives and PBS container backups, newest first.
Use `limit` (default 50, maximum 200) and pass `next_offset` as `offset`.
Node or pool restrictions require a visible source container. An archive
whose source was deleted may therefore require a different connection.

Create with `{"action":"create","id":220,"storage":"vault"}`. Use
`dry_run` first to review `excluded`. The root disk is included. Additional
managed mounts need `backup=1` to include their contents. Detached disks
are excluded. The server requests snapshot mode and zstd, disables pruning
and checks for one new archive after the task finishes. Stop the container
first if live snapshots are unsupported. When using `wait=false`, follow
the task with `task_get` and list archives again for the exact ID.

Restore a trusted archive with the following arguments.

```json
{
  "action": "restore",
  "node": "a",
  "backup": "vault:backup/vzdump-lxc-220-2026_12_24-01_02_03.tar.zst",
  "storage": "ssd",
  "dry_run": true
}
```

Here `storage` holds the restored disks. Omit `vmid` to allocate a free ID
or specify a free one. Set `pool` for a new guest if required. The guest
stays stopped with new MAC addresses. Check static addresses and inherited
boot settings before starting it. The server reads the archive configuration
to check resources and bridges. It rejects device mounts, host paths,
hooks and raw LXC directives.

Replacing a guest requires both `vmid` and `overwrite: true`. The guest
must be stopped, unprotected and outside HA management. Its pool and
existing UID are retained. A conflicting archive UID blocks replacement.
Replacement destroys the old disks and a restore failure can leave the
old guest unavailable. Avoid concurrent changes during restoration.

To remove one archive, pass `action: "delete"` and the exact `backup`
value returned by list. Protected archives cannot be removed. Safe mode
requires approval for deletion and replacement.

### lxc_template

List local sources with `{"action":"list","node":"a"}`. Each item carries
its node. An `image` source has an exact volume ID in `image`. A `template`
source has a guest `id` and name. Filtering by `storage` returns images
only. Use `{"action":"available","node":"a"}` to list official Proxmox
catalogue filenames. Both lists support `limit` and `offset`.

Download with `{"action":"download","node":"a","storage":"local","image":"debian-13"}`.
Use a unique OS alias or official filename. An existing image is never
intentionally replaced. The result includes the resolved image volume ID.
For deletion, use the exact local ID and matching storage.

```json
{
  "action": "delete",
  "node": "a",
  "storage": "local",
  "image": "local:vztmpl/debian-13-standard_13.1-1_amd64.tar.zst",
  "dry_run": true
}
```

Deletion applies only to local image files. The server checks size and
timestamp again after approval. Avoid concurrent file changes because the
storage API has no conditional delete.

Preview conversion with `{"action":"convert","id":220,"dry_run":true}`.
The guest must be stopped, unprotected, outside HA management and free
of snapshots. A converted guest keeps its ID and cannot start normally.
Clone it to run a new container. Safe mode requires approval for conversion
and image deletion.

Some Proxmox versions start conversion without returning a task ID.
The server checks inventory and guest configuration until it can verify
the template or the deadline expires. With `wait: false`, check
`lxc_template` list for the converted ID before cloning. Inspect the guest
before retrying an unconfirmed conversion.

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
{"status":"preview","connection":"lab","node":"pve1","id":220,"steps":[{"action":"lxc_template.download","effect":"download the image"},{"action":"lxc_create","effect":"create demo"},{"action":"lxc_power.start","effect":"start the new container"}],"approval_required":true}
```

After approval on a live call, a timeout during creation might return the
following result. The task identifier is illustrative.

```json
{"status":"running","connection":"lab","node":"pve1","id":220,"task_id":"UPID:pve1:…","remaining_steps":["lxc_power.start"]}
```

Pass the complete identifier unchanged to `task_get`. Each call reads
the status once. It never submits the actions in `remaining_steps`.
Inspect the container before requesting those actions separately.

The task must belong to the configured API token on an
allowed node. Image downloads are node tasks. With a pool allowlist, guest tasks must identify a
currently visible container. A deleted guest or a task without a
verifiable guest ID cannot be checked under that restriction.

Over HTTP, callers can only check their own last 1,024 submissions with
task IDs across all connections. This history survives reconnects but
resets on server restart. Read-only HTTP clients cannot submit tasks,
so they do not see `task_get`.

```json
{"connection":"lab","node":"pve1","task_id":"UPID:pve1:…"}
```

Check `lxc_get` before requesting any remaining steps. Polling does not
resume the workflow. See [recovery](architecture.md#recovery).

# Product specification

See the [README](README.md) for setup and the [compatibility guide](docs/compatibility.md) for public contracts and upgrades.

An MCP client should be able to ask for a Debian container, discover where it
can run, create it and verify its state without constructing Proxmox API paths.
The server manages LXC through the Proxmox VE REST API. It has no shell,
guest command execution, VM management, scheduler or external inventory.

## Getting started

The default command is `proxmox-lxc-mcp serve` over stdio. For a single
connection, set `PROXMOX_URL` to the HTTPS origin and `PROXMOX_TOKEN` to a
Proxmox API token in `user@realm!tokenid=secret` format. This creates a
read-only connection named `default`. TLS verification is on.

- `init` checks the connection and permissions, detects supported MCP clients
  and offers to register the server. Show the proposed change first.
  Preserve unrelated settings and provide a copyable snippet if registration
  is unavailable. Reference secrets by environment variable.
- `doctor` checks configuration, TLS, authentication and visible capabilities
  without making changes. Identify missing permissions where known.
- `serve --config config.yaml` selects explicit configuration. Never merge
  an implicit connection into an explicit list.
- `version` and `help` work offline.

## Example configuration

```yaml
transport: stdio
mode: safe
connections:
  lab:
    url: https://pve.example.org:8006
    token: "${PVE_LAB_TOKEN}"
    nodes: [pve1]
    storages: [local, local-lvm]
    bridges: [vmbr1]
    pools: [lab]
    protected_vmids: [100, 101]
    allow_privileged: false
    auto_download: true
    limits:
      max_cores: 8
      max_memory: 16384
      max_disk: 128
    defaults:
      pool: lab
      storage: local-lvm
      template_storage: local
presets:
  dev:
    os: debian-13
    cores: 2
    memory: 4096
    disk: 24
disabled_tools: [lxc_migrate]
confirm_actions: [lxc_create]
audit:
  destination: stderr
```

Reject unknown keys, missing secret variables and invalid limits at startup.
Memory and swap use MiB. Disk sizes use GiB. Limits apply to the resulting
container, including all managed disks. Reject a change if compliance cannot
be established. Never silently reduce a request to fit.

## Access

| Mode | Behaviour |
| --- | --- |
| `readonly` (default) | Read actions only. Reject write requests including previews. |
| `safe` | Allow writes within policy. Require interactive approval for disruptive or irreversible changes. |
| `full` | Allow writes within policy. Only explicitly configured approvals apply. |

In safe mode require approval for stopping or restarting a container, reducing
CPU, memory or swap, changing privileges or existing networking, growing,
moving, detaching or deleting disks, rolling back or deleting snapshots,
deleting backups or images, overwriting a container, converting it to a
template, migrating or deleting it. Confirm the whole plan before its first
write. Extra `confirm_actions` entries use a tool name or `tool.action`.

All modes respect upstream permissions, disabled tools and resource rules.
An omitted allowlist adds no restriction. An empty list permits nothing.
Protected IDs cannot be modified, including through restore. Privileged
containers require explicit permission. See [access enforcement](docs/architecture.md).

## Monitoring

Expose read-only `node_status`, `node_metrics`, `lxc_status` and `lxc_metrics`
without changing existing tools. Separate current usage from capacity and
cumulative counters from RRD rates. Default history to a day with AVERAGE
consolidation. Preserve missing values and timestamps; never fill gaps with
zero. Apply existing connection, node and guest visibility before target
reads. Return bounded pages. See the [monitoring contract](docs/metrics.md).

## Creation

1. Merge explicit arguments over a named preset, then connection defaults,
   server defaults and built-ins. Treat the source as one choice. An explicit
   template replaces a preset OS. Reject two sources at the same level.
2. Resolve a unique permitted node, pool, storage and network. Ask for a
   choice when multiple candidates remain. Check content type, available
   space and node capabilities. Use the next available ID unless supplied.
3. For an OS image, accept an alias such as `debian-13` or an exact image
   reference. If missing, download only from the official Proxmox appliance
   catalogue by default. Allow `auto_download: false`. Never fetch arbitrary
   URLs. A preview reports any download without performing it.
4. For a container template, resolve a unique VMID or name. Default to a full
   clone. Check linked clone support when requested. Preserve inherited
   resources unless overridden. Never shrink a disk.
5. Apply requested settings, start if requested and read back effective and
   pending values. Report any incomplete steps and the assigned ID.

Fresh images default to one core, 512 MiB memory, 512 MiB swap, 8 GiB root
disk and unprivileged execution. Use IPv4 DHCP on the sole eligible bridge
unless networks are supplied. Accept SSH public keys at image creation.
Default to `start: true` and `onboot: false`. Never infer overwrite,
deletion, forced shutdown or rollback. The server does not allocate IPs.

See the [tool reference](docs/tools.md) for request and result fields.

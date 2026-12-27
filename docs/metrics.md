# Current status and RRD history

The four monitoring tools use GET requests only and are available in readonly,
safe and full modes. They never read container configuration or change a guest.
Refresh MCP discovery after upgrading. Existing tools and their schemas stay
unchanged. This is an additive change intended for v0.2.0.

## Targets and access

Supply `connection` when multiple connections are visible. Node tools accept
an exact `node`, or omit it when exactly one permitted online node is visible.
They reject an ambiguous selection. LXC tools require exactly one positive
integer `id` or exact hostname `name`; an optional `node` narrows matching.
Names shared by multiple visible guests require an ID or node. Guests must
appear as LXC in the selected connection's cluster inventory and satisfy node
and pool allowlists before any target status or history request.

All four tools respect HTTP client connection and node restrictions and
`disabled_tools`. LXC tools also respect pool restrictions. Protected VMIDs
remain readable, as with `lxc_get`; protection prevents mutations. A node's
aggregate metrics describe the whole host, including workloads outside a
caller's pool. Pool, storage and bridge restrictions do not partition host
metrics. Disable `node_status` and `node_metrics`, or remove that node from
visibility, if those aggregates must be withheld.

Use a separate read-only PVE API token. The minimum endpoint privileges are:

| Tools | Proxmox privilege and path |
| --- | --- |
| `node_status`, `node_metrics` | `Sys.Audit` on `/nodes/<node>` |
| `lxc_status`, `lxc_metrics` | `VM.Audit` on `/vms/<vmid>` (directly, or via a pool ACL that grants access to the guest) |

The token must also see the selected node in `GET /nodes`, or the container in
`GET /cluster/resources?type=vm`. With privilege separation, both the token
and its user need the relevant grants. No `Sys.Modify`, guest configuration,
storage allocation, power or console privileges are needed. Application
allowlists can narrow upstream visibility but cannot grant PVE permissions.

## Current values

Example MCP calls (tool name followed by its JSON arguments):

```text
node_status {"connection":"lab","node":"pve1"}
lxc_status {"connection":"lab","id":220}
```

Both return `status: "completed"`, `connection`, `node`, `observed_at`,
`usage` and `capacity`. LXC results also include `id`, the name when known,
and `power_state` (`running` or `stopped`). `observed_at` is the MCP server's
observation time in Unix seconds UTC, not an upstream measurement time.
`uptime_seconds` is the uptime reported by PVE when available.

| Field | Meaning |
| --- | --- |
| `usage.cpu_fraction` | PVE CPU usage fraction, not a percent; 0.25 means 25%. Node CPU is relative to the host; LXC CPU is relative to the guest's usable CPUs. |
| `usage.memory_bytes` | Current used RAM, not the configured limit |
| `usage.root_disk_bytes` | Used space on the node root filesystem or LXC root disk |
| `capacity.cpu_cores` | Node logical CPUs (`cpuinfo.cpus`) or LXC maximum usable CPUs (`cpus`) |
| `capacity.memory_bytes` | Node total RAM or LXC memory limit |
| `capacity.root_disk_bytes` | Node root filesystem size or LXC root disk size |
| `usage.network_in_bytes`, `usage.network_out_bytes` | LXC cumulative received/sent bytes since guest start, not rates |
| `usage.disk_read_bytes`, `usage.disk_write_bytes` | LXC cumulative block-device IO bytes since guest start, when supported by the backend |

Capacity and usage come from the same status response. Missing fields are
omitted, including for stopped guests; cluster inventory is never substituted
for missing usage or capacity. A reported zero remains zero. Cumulative LXC
counters may reset at restart. Node status has no corresponding network or
block IO counters; those fields remain absent. Disk usage is not an inventory
of storage pools or guest mount points. No raw configs or unrecognized API
fields are returned.

## History

```text
node_metrics {"connection":"lab","node":"pve1","timeframe":"day","cf":"AVERAGE","limit":200}
lxc_metrics {"connection":"lab","name":"dev-api","node":"pve1","timeframe":"day","cf":"MAX","limit":200}
```

`timeframe` accepts `hour`, `day` (default), `week`, `month` or `year`.
`cf` accepts PVE consolidation functions `AVERAGE` (default) or `MAX`.
The server passes these selections to PVE and performs no additional
aggregation, interpolation, rate conversion or downsampling. `decade` is not
exposed, so both node and LXC history share the same range choices.

The result echoes `timeframe` and `cf`, identifies the target, and returns
`samples` in upstream chronological order. Each sample has `time` as Unix
seconds UTC. Use adjacent timestamps to determine actual resolution; do not
assume a fixed interval. PVE 9's new RRD format normally provides one-minute
day data (1,440 buckets); older or migrated archives can be coarser or combine
resolutions. Retention and coverage depend on PVE and its installed RRD data.
The tool requests a day of history by default; it cannot manufacture samples
before collection began or guarantee a full day of non-missing values.

| Sample field | PVE node source | PVE LXC source | Unit |
| --- | --- | --- | --- |
| `cpu_fraction` | `cpu` | `cpu` | fraction |
| `memory_used_bytes` | `memused` | `mem` | bytes |
| `memory_total_bytes` | `memtotal` | `maxmem` | bytes |
| `root_disk_used_bytes` | `rootused` | `disk` | bytes |
| `root_disk_total_bytes` | `roottotal` | `maxdisk` | bytes |
| `network_in_bytes_per_second` | `netin` | `netin` | bytes/second |
| `network_out_bytes_per_second` | `netout` | `netout` | bytes/second |
| `disk_read_bytes_per_second` | unavailable | `diskread` | bytes/second |
| `disk_write_bytes_per_second` | unavailable | `diskwrite` | bytes/second |

RRD IO fields are already rates from PVE; status IO fields are counters.
Node root filesystem usage and LXC block IO depend on the filesystem,
storage backend and PVE collection support. Node disk throughput, per-interface
traffic, per-mount usage, PSI and arbitrary RRD fields are not exposed.

A missing or JSON-null metric is omitted; it is never filled with zero.
A bucket with no known metrics still appears as `{"time":1700000000}`.
Entirely missing timestamps are not synthesized. Empty upstream series return
`samples: []` and `total_samples: 0`. Missing/null top-level data, malformed
known numbers, negative values, missing timestamps, duplicate or unordered
timestamps cause a sanitized error rather than fabricated data.

`limit` defaults to 200 and accepts 1–200. `offset` is a non-negative sample
index. `total_samples` counts the complete upstream response, including gaps.
Pass `next_offset` with the same target, timeframe, cf and limit to retrieve
more samples. Absence of `next_offset` means the end; an offset past the end
returns an empty page. Every call refetches the moving RRD window, so offsets
are not a stable historical cursor. For exports, collect pages promptly and
deduplicate by sample time; concurrent window shifts can still omit points.
There is no arbitrary start/end query or server-side snapshot.

The server rejects upstream series above 4,096 samples or monitoring payloads
above 2 MiB after receipt, and returns at most 200 samples per call. The HTTP
client and request context bound waits; cancellation is propagated to PVE.
Transport, permission and API errors return MCP `isError` with sanitized
messages and no raw upstream body. No automatic retry is performed.

## Contract sources and validation limits

The [tracked API schema](../internal/schema/operations.txt) covers parameters,
permissions and responses. PVE deliberately leaves RRD item properties open,
so the source-to-field mapping also follows PVE's
[RRD fetcher](https://github.com/proxmox/pve-cluster/blob/master/src/PVE/RRD.pm)
and [statistics collector](https://github.com/proxmox/pve-manager/blob/master/PVE/Service/pvestatd.pm).
These links describe upstream development; behavior on a specific installed
version still needs validation. Offline tests cover HTTPS fixtures and MCP
schemas, access denial, incomplete data, errors, timeouts and pagination.
They do not establish live compatibility on any production node.

# proxmox-lxc-mcp

A lightweight, agent-friendly MCP server for managing LXC containers on Proxmox VE.

The server defaults to read-only access over stdio.
For multiple clients, configure [Streamable HTTP](docs/architecture.md#transports-and-identity)
with separate bearer tokens and permissions.
Use `cluster_info` to discover resources, `lxc_list` to find containers,
`lxc_get` to inspect runtime state and pending changes, and `task_get` to
check a Proxmox task. Use `lxc_disk` to list volumes. Safe and full modes
also support creation, cloning, settings changes, disk and network management, power operations,
snapshots, backups, templates, migration and deletion of stopped containers.

## Install

Target Proxmox VE 9.x. [Proxmox VE 8.x](docs/verification.md#proxmox-ve-8) is unsupported.
Live checks covered 9.3.1 on a single node with
directory storage. See [tested limits](docs/verification.md#tested-scope)
before using other storage backends or cross-node operations.

[GitHub releases](https://github.com/deyna256/proxmox-lxc-mcp/releases)
provide Linux and macOS (darwin) tarballs and Windows zip files for amd64
and arm64. For example, after v0.1.0 is published, run in a new directory
on Linux amd64 with GNU coreutils.

```sh
set -eu
base=https://github.com/deyna256/proxmox-lxc-mcp/releases/download/v0.1.0
archive=proxmox-lxc-mcp_0.1.0_linux_amd64.tar.gz
curl -fsSLO "$base/$archive"
curl -fsSLO "$base/checksums.txt"
sha256sum --check --ignore-missing checksums.txt
tar -xzf "$archive"
./proxmox-lxc-mcp version
```

Expect `proxmox-lxc-mcp 0.1.0`. Use the extracted executable in place of
`./bin/proxmox-lxc-mcp` below. For Docker on Linux amd64, pass the two
environment variables described below from your MCP client and keep stdin
open without a terminal.

```sh
docker run --rm -i -e PROXMOX_URL -e PROXMOX_TOKEN ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0
```

The image runs as UID 65532. For file configuration, mount the config and
any private CA read-only at paths readable by that user and append
`serve --config /config.yaml` with the mounted config path.

## Build from source

With Go 1.27.5 or later, build the executable and check its version.

```sh
go build -o bin/proxmox-lxc-mcp .
./bin/proxmox-lxc-mcp version
```

Set your MCP client's command to the absolute path of the executable.
The default command and `serve` both read MCP requests from stdin, reserve
stdout for protocol messages and exit when stdin closes. Run `help` for
offline usage instructions.

## Connect to Proxmox

For one connection, set `PROXMOX_URL` to an HTTPS origin such as
`https://pve.example.org:8006` and supply `PROXMOX_TOKEN` through your
client's environment in `user@realm!tokenid=secret` format. The connection
name is `default`. Without either variable the tool list is empty.
Providing only one variable fails at startup.

For multiple connections or a private CA, run
`./bin/proxmox-lxc-mcp serve --config config.yaml`. The file replaces
the implicit connection. Here is a minimal restricted example.

```yaml
connections:
  lab:
    url: https://pve.example.org:8006
    token: "${PVE_LAB_TOKEN}"
    nodes: [pve1]
    storages: [local, local-lvm]
    bridges: [vmbr0]
    pools: [lab]
presets:
  dev:
    os: debian-13
    cores: 2
    memory: 4096
    disk: 24
```

TLS verification is always enabled. Set `ca_file` on a connection to a
PEM CA file if your system trust store lacks the issuer. Omitted allowlists
use the token's visibility. An empty list permits nothing.

Call `cluster_info` with `{}` for a single connection, or pass
`{"connection":"lab","node":"pve1"}` to select an online node. The
connection name is required when several are configured. Capacity values
use bytes. Storage capabilities reflect the visible content types
`rootdir` and `vztmpl`. They do not guarantee permission to create guests.

## Check access and register a client

Run `./bin/proxmox-lxc-mcp doctor` with the environment above, or supply
`--config /absolute/path/config.yaml`. The command checks each connection
using GET requests only. It verifies TLS and token authentication, reads
reported grants and lists visible online nodes, versions, storage support
and bridge counts. A reported grant may apply to only part of the cluster.
No write permissions are exercised. Missing `VM.Audit` or no visible online
nodes prevent registration. Other missing grants are informational.

Run `./bin/proxmox-lxc-mcp init` with the same options to repeat the checks
and preview a new entry in each detected VS Code or Cursor user profile.
Only `y` or `yes` saves it. Existing entries are never replaced. For
conflicts, JSON with comments or missing profiles, merge the printed snippet
manually. Saving reformats JSON. Run the installed binary, since `go run` creates a temporary executable.
Keep the executable and config at stable
paths and use absolute paths for CA files and audit logs.

For [VS Code](https://code.visualstudio.com/docs/agents/reference/mcp-configuration)
the environment-based stdio entry in the user profile's `mcp.json` looks
like this. Replace the executable path and start the editor with the required
environment variables. A YAML configuration uses `args` with `serve`,
`--config` and the absolute file path instead.

```json
{
  "servers": {
    "proxmox-lxc-mcp": {
      "type": "stdio",
      "command": "/usr/local/bin/proxmox-lxc-mcp",
      "env": {
        "PROXMOX_URL": "${env:PROXMOX_URL}",
        "PROXMOX_TOKEN": "${env:PROXMOX_TOKEN}"
      }
    }
  }
}
```

For [Streamable HTTP](docs/architecture.md#transports-and-identity), run
`serve --config /absolute/path/config.yaml` separately. Give the editor
only its own client token in `PROXMOX_MCP_TOKEN`. The loopback entry for
[Cursor](https://cursor.com/docs/context/mcp) in `~/.cursor/mcp.json` is
shown below. For TLS, set `PROXMOX_MCP_URL` to the full HTTPS endpoint
including `/mcp` and use `${env:PROXMOX_MCP_URL}` as the URL.

```json
{
  "mcpServers": {
    "proxmox-lxc-mcp": {
      "type": "http",
      "url": "http://127.0.0.1:8080/mcp",
      "headers": {"Authorization": "Bearer ${env:PROXMOX_MCP_TOKEN}"}
    }
  }
}
```

## Inspect containers

For a single connection, call `lxc_list` with
`{"name":"dev-*","status":"running","limit":10}`. Use a returned ID
with `lxc_get`, for example `{"id":220}`. An exact name also works.
If several containers share that name, select a visible ID or specify
the node. See the [read examples](docs/tools.md#reading-containers).

## Create from an image

Set `mode: safe` at the top level of the example configuration. Call
`lxc_create` with the following arguments to preview the proposed VMID,
image, resources, network and start step without writing anything.

```json
{"hostname":"demo","preset":"dev","storage":"local-lvm","template_storage":"local","dry_run":true}
```

Remove `dry_run` to apply the request. The server checks placement again.
The default is an unprivileged container with DHCP on the sole eligible
bridge. Set `start: false` to leave it stopped. To require a local image,
set `auto_download: false`. Use `confirm_actions: [lxc_create]` to require
interactive approval. See [creation options](docs/tools.md#creating-containers).

## Clone a template

Call `lxc_create` with `{"hostname":"demo","template":"200","dry_run":true}`.
Use the template VMID as a string or its exact hostname. Full clones are
the default. For a linked clone set `clone_mode` to `linked`. The server
checks support before submitting the plan. See [clone options](docs/tools.md#cloning-templates).

## Change resources

Preview a memory change with `lxc_update` and
`{"id":220,"memory":2048,"dry_run":true}`. List volumes with
`lxc_disk` and `{"action":"list","id":220}`. To preview growing the
root disk to 16 GiB, use `lxc_disk` with
`{"action":"resize","id":220,"disk":"rootfs","size":16,"dry_run":true}`.
Sizes are absolute. Use `add` for new mounts. Moving or detaching a disk
retains its data. Permanent deletion requires the unused slot and exact
volume ID. See [disk operations](docs/tools.md#lxc_disk).
See [resource changes](docs/tools.md#resource-changes).

## Change a network interface

Use `lxc_network` with `{"action":"list","id":220}` to see current and
pending interfaces. Preview enabling the firewall on one interface with
`{"action":"update","id":220,"networks":[{"id":"net0","firewall":true}],"dry_run":true}`.
Omitted settings are preserved. See [network operations](docs/tools.md#lxc_network).

## Find a reusable source

Use `lxc_template` with `{"action":"list"}` to find local images and
container templates. Pass an image volume ID as `os` to `lxc_create`,
or pass a guest template ID as a string in `template`.
See [downloads and conversion](docs/tools.md#lxc_template).

## Take a snapshot

Use `lxc_snapshot` with `{"action":"create","id":220,"snapshot":"before-upgrade"}`
on supported storage. List snapshots with `{"action":"list","id":220}`.
[Rollback](docs/tools.md#lxc_snapshot) discards later changes and requires a
stopped container outside HA management.

## Back up and restore

Preview `lxc_backup` with
`{"action":"create","id":220,"storage":"vault","dry_run":true}`.
Review excluded volumes and remove `dry_run` to proceed. Use the exact
returned `backup` ID to [restore to a new stopped container](docs/tools.md#lxc_backup).

## Move a container within its cluster

Preview `lxc_migrate` with
`{"id":220,"target_node":"pve2","dry_run":true}`.
Running guests require `restart: true` and experience downtime.
See [storage mapping and verification](docs/tools.md#migration).

## Shut down and remove a container

Preview a graceful shutdown with `lxc_power` and
`{"id":220,"action":"shutdown","dry_run":true}`. Remove `dry_run` to proceed.
If the wait expires, check the task and container state. The server never
switches to a forced stop. Once stopped, preview `lxc_delete` with
`{"id":220,"dry_run":true}`. Deletion removes managed disks, including
detached disks referenced in the configuration. Separate backups remain.
See [power and deletion](docs/tools.md#power-and-deletion).

## Access policy

Use `disabled_tools` to remove tools from
discovery and block direct calls. For example, add the following settings
to the top level of the connection file.

```yaml
mode: readonly
disabled_tools: [lxc_get]
audit:
  destination: stderr
```

The default `readonly` hides write tools and blocks even previews.
Use `confirm_actions` to require interactive approval for an entire tool
or a specific action such as `lxc_power.start`. Per connection, use
`protected_vmids`, `allow_privileged` (default false) and positive limits
for `max_cores`, `max_memory` (MiB) and `max_disk` (GiB across managed disks).
See the [access rules](SPEC.md#access) and [approval flow](docs/architecture.md#approval-flow).

## Project guide

- [Specification and configuration](SPEC.md)
- [MCP tools and examples](docs/tools.md)
- [Architecture and access control](docs/architecture.md)
- [Release checks and tested limits](docs/verification.md)
- [Roadmap](ROADMAP.md)
- [Contributing](CONTRIBUTING.md)

## License

You may use proxmox-lxc-mcp under either the [MIT License](LICENSE-MIT) or the [Apache License 2.0](LICENSE-APACHE), at your option.

SPDX identifier `MIT OR Apache-2.0`.

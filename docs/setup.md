# Setup and workflows

Start with the [read-only quick start](../README.md#quick-start).
The commands below assume the executable is in the current directory.
For a source build, use `./bin/proxmox-lxc-mcp` instead.

## Installation options

[Release archives](https://github.com/deyna256/proxmox-lxc-mcp/releases/tag/v0.1.0)
cover Linux, macOS and Windows on amd64 and arm64.

### Go install

With Go 1.27.5 or later, install the tagged module from any directory.

```sh
go install github.com/deyna256/proxmox-lxc-mcp@v0.1.0
```

Use the executable in `GOBIN` (normally `$HOME/go/bin` when unset with
the default GOPATH). Go builds report `dev` because the release pipeline
sets the version at link time. Use `go version -m` with the executable
path to check the module version. Substitute the installed path for
`./proxmox-lxc-mcp` below. Continue with [read access](#check-read-access).

### Release binary

Run in a new directory on Linux amd64 with Bash and GNU coreutils.
Keep the executable here so your editor can find it after registration.

```bash
base=https://github.com/deyna256/proxmox-lxc-mcp/releases/download/v0.1.0
archive=proxmox-lxc-mcp_0.1.0_linux_amd64.tar.gz
curl -fsSLO --retry 3 "$base/$archive" &&
curl -fsSLO --retry 3 "$base/checksums.txt" &&
sha256sum --check --ignore-missing checksums.txt &&
tar -xzf "$archive" &&
./proxmox-lxc-mcp version
```

Expect `proxmox-lxc-mcp 0.1.0`.

### Check read access

Use a read-only API token with `VM.Audit` on your containers and access to
at least one online node. Replace the URL and enter the full token as
`user@realm!tokenid=secret` at the hidden prompt. For a private CA outside
your system trust store, use a [configuration file](#connect-to-proxmox)
with `ca_file`. Append `--config /absolute/path/config.yaml` to `doctor` and `init`.

```bash
export PROXMOX_URL='https://pve.example.org:8006'
read -rsp 'Proxmox API token: ' PROXMOX_TOKEN
echo
export PROXMOX_TOKEN
./proxmox-lxc-mcp doctor
```

Look for `TLS and authentication OK` and your node name. Missing write
grants are expected. The check uses only GET requests.

### Register VS Code or Cursor

First [install a binary](#installation-options) and [check read access](#check-read-access).
Run the following command from the binary directory in the same shell.

```bash
./proxmox-lxc-mcp init
```

Review the proposed VS Code or Cursor entry. Type `yes` to save it.
The entry references environment variables. Fully quit and reopen your
editor from the same shell so it inherits them. Supply them again in
future sessions. For another stdio client, use the absolute path to the
binary as its command and pass both variables in its environment.
If using a configuration file, include the arguments
`serve --config /absolute/path/config.yaml` and supply the variables it references.

### Docker

For Docker on Linux amd64, pass the two variables from your MCP client
and keep stdin open without a terminal.

```sh
docker run --rm -i -e PROXMOX_URL -e PROXMOX_TOKEN ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0
```

The image runs as UID 65532. Mount any configuration and CA files
read-only at paths readable by that user and append `serve --config /config.yaml`
for a configuration mounted at `/config.yaml`.

### Docker with a private CA

Use the [YAML configuration](#connect-to-proxmox) with `ca_file: /ca.pem`.
In the [Codex example](../README.md#quick-start), replace `args` with
the following array. Substitute absolute host paths readable by UID 65532.
The YAML supplies the URL and references `PROXMOX_TOKEN`.

```toml
args = [
  "run", "--rm", "-i", "-e", "PROXMOX_TOKEN",
  "-v", "/absolute/path/config.yaml:/config.yaml:ro",
  "-v", "/absolute/path/ca.pem:/ca.pem:ro",
  "ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0", "serve", "--config", "/config.yaml"
]
```

### Build from source

To build from source with Go 1.27.5 or later, run from the repository root.

```sh
go build -o bin/proxmox-lxc-mcp .
./bin/proxmox-lxc-mcp version
```

## Connect to Proxmox

For one connection, set `PROXMOX_URL` to an HTTPS origin such as
`https://pve.example.org:8006` and supply `PROXMOX_TOKEN` through your
client's environment in `user@realm!tokenid=secret` format. The connection
name is `default`. With neither variable set the tool list is empty.
Providing only one variable fails at startup.

For multiple connections or a private CA, run
`./proxmox-lxc-mcp serve --config config.yaml`. The file replaces
the implicit connection. Replace the URL and adapt or omit the node,
storage, bridge and pool filters for your cluster. Uncomment the CA path
and set it to your PEM file if you use a private CA.

```yaml
connections:
  lab:
    url: https://pve.example.org:8006
    token: "${PROXMOX_TOKEN}"
    # ca_file: /absolute/path/ca.pem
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

Run `./proxmox-lxc-mcp doctor` with the environment above, or supply
`--config /absolute/path/config.yaml`. The command checks each connection
using GET requests only. It verifies TLS and token authentication, reads
reported grants and lists visible online nodes, versions, storage support
and bridge counts. A reported grant may apply to only part of the cluster.
No write permissions are exercised. Missing `VM.Audit` or no visible online
nodes prevent registration. Other missing grants are informational.

Run `./proxmox-lxc-mcp init` with the same options to repeat the checks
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

For [Streamable HTTP](architecture.md#transports-and-identity), run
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
the node. See the [read examples](tools.md#reading-containers).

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
interactive approval. See [creation options](tools.md#creating-containers).

## Clone a template

Call `lxc_create` with `{"hostname":"demo","template":"200","dry_run":true}`.
Use the template VMID as a string or its exact hostname. Full clones are
the default. For a linked clone set `clone_mode` to `linked`. The server
checks support before submitting the plan. See [clone options](tools.md#cloning-templates).

## Change resources

Preview a memory change with `lxc_update` and
`{"id":220,"memory":2048,"dry_run":true}`. List volumes with
`lxc_disk` and `{"action":"list","id":220}`. To preview growing the
root disk to 16 GiB, use `lxc_disk` with
`{"action":"resize","id":220,"disk":"rootfs","size":16,"dry_run":true}`.
Sizes are absolute. Use `add` for new mounts. Moving or detaching a disk
retains its data. Permanent deletion requires the unused slot and exact
volume ID. See [disk operations](tools.md#lxc_disk).
See [resource changes](tools.md#resource-changes).

## Change a network interface

Use `lxc_network` with `{"action":"list","id":220}` to see current and
pending interfaces. Preview enabling the firewall on one interface with
`{"action":"update","id":220,"networks":[{"id":"net0","firewall":true}],"dry_run":true}`.
Omitted settings are preserved. See [network operations](tools.md#lxc_network).

## Find a reusable source

Use `lxc_template` with `{"action":"list"}` to find local images and
container templates. Pass an image volume ID as `os` to `lxc_create`,
or pass a guest template ID as a string in `template`.
See [downloads and conversion](tools.md#lxc_template).

## Take a snapshot

Use `lxc_snapshot` with `{"action":"create","id":220,"snapshot":"before-upgrade"}`
on supported storage. List snapshots with `{"action":"list","id":220}`.
[Rollback](tools.md#lxc_snapshot) discards later changes and requires a
stopped container outside HA management.

## Back up and restore

Preview `lxc_backup` with
`{"action":"create","id":220,"storage":"vault","dry_run":true}`.
Review excluded volumes and remove `dry_run` to proceed. Use the exact
returned `backup` ID to [restore to a new stopped container](tools.md#lxc_backup).

## Move a container within its cluster

Preview `lxc_migrate` with
`{"id":220,"target_node":"pve2","dry_run":true}`.
Running guests require `restart: true` and experience downtime.
See [storage mapping and verification](tools.md#migration).

## Shut down and remove a container

Preview a graceful shutdown with `lxc_power` and
`{"id":220,"action":"shutdown","dry_run":true}`. Remove `dry_run` to proceed.
If the wait expires, check the task and container state. The server never
switches to a forced stop. Once stopped, preview `lxc_delete` with
`{"id":220,"dry_run":true}`. Deletion removes managed disks, including
detached disks referenced in the configuration. Separate backups remain.
See [power and deletion](tools.md#power-and-deletion).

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
See the [access rules](../SPEC.md#access) and [approval flow](architecture.md#approval-flow).

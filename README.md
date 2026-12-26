# proxmox-lxc-mcp

Manage **Proxmox VE 9.x LXC containers** from an MCP client such as VS Code
or Cursor. Ask which guests have pending changes, preview a resize or
create a Debian container and verify that it started.

The server starts **read-only** over stdio. It uses the Proxmox REST API
without SSH or a shell inside the guest. You choose which resources the
agent can see, which changes it can make and when it needs approval.

[Quick start](#quick-start) · [Setup and workflows](docs/setup.md) ·
[14 MCP tools](docs/tools.md) · [Releases](https://github.com/deyna256/proxmox-lxc-mcp/releases)

## Quick start

### 1. Install the binary

Run in a new directory on Linux amd64 with Bash and GNU coreutils.
Keep the executable here so your editor can find it after registration.
For other platforms, see [installation options](#installation-options).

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

### 2. Check read access

Use a read-only API token with `VM.Audit` on your containers and access to
at least one online node. Replace the URL and enter the full token as
`user@realm!tokenid=secret` at the hidden prompt. For a private CA outside
your system trust store, use a [configuration file](docs/setup.md#connect-to-proxmox)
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

### 3. Connect your client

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

Try this request in your client.

> List the LXC containers I can see. Show each ID, node and power state.
> For the first running container, show its current and pending memory settings.

The agent can use `lxc_list` and `lxc_get` for this request. If no tools
appear, check that the client passed both variables to the server.

## What you can do

| Goal | Workflow |
| --- | --- |
| Find capacity | [Discover nodes, storage and bridges](docs/setup.md#connect-to-proxmox) |
| Provision a guest | [Create from an image](docs/setup.md#create-from-an-image) or [clone a template](docs/setup.md#clone-a-template) |
| Adjust a container | [Change memory or disks](docs/setup.md#change-resources) and [edit network interfaces](docs/setup.md#change-a-network-interface) |
| Protect data | [Take a snapshot](docs/setup.md#take-a-snapshot) or [back up and restore](docs/setup.md#back-up-and-restore) |
| Manage the lifecycle | [Move a guest](docs/tools.md#migration), [control power or delete a stopped guest](docs/tools.md#power-and-deletion) |

Writes and previews require an explicit [access policy](docs/setup.md#access-policy).
Start with a restricted connection and `dry_run: true`. Review the plan
before applying it. If a call times out, check the returned task ID with
`task_get` and inspect the guest before deciding whether to retry.

## Installation options

[Release archives](https://github.com/deyna256/proxmox-lxc-mcp/releases/tag/v0.1.0)
cover Linux, macOS and Windows on amd64 and arm64.

For Docker on Linux amd64, pass the two variables from your MCP client
and keep stdin open without a terminal.

```sh
docker run --rm -i -e PROXMOX_URL -e PROXMOX_TOKEN ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0
```

The image runs as UID 65532. Mount any configuration and CA files
read-only at paths readable by that user and append `serve --config /config.yaml`
for a configuration mounted at `/config.yaml`.

To build from source with Go 1.27.5 or later, run from the repository root.

```sh
go build -o bin/proxmox-lxc-mcp .
./bin/proxmox-lxc-mcp version
```

## Compatibility and documentation

Live checks covered Proxmox VE 9.3.1 on one node with directory storage.
Review [tested limits](docs/verification.md#tested-scope) before using
other storage backends or cross-node operations. Proxmox VE 8 and older
are unsupported.

- [Compatibility, upgrades and error codes](docs/compatibility.md)
- [Client registration and connection examples](docs/setup.md#check-access-and-register-a-client)
- [Streamable HTTP and per-client permissions](docs/architecture.md#transports-and-identity)
- [Configuration and access rules](SPEC.md) · [Tool reference](docs/tools.md)
- [Agent benchmark](docs/comparison.md) · [Roadmap](ROADMAP.md) · [Contributing](CONTRIBUTING.md)

## License

Choose either [MIT](LICENSE-MIT) or [Apache 2.0](LICENSE-APACHE).

SPDX identifier `MIT OR Apache-2.0`.

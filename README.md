# proxmox-lxc-mcp

Manage **Proxmox VE 9.x LXC containers** from an MCP client such as Codex,
VS Code or Cursor. Ask which guests have pending changes, preview a resize or
create a Debian container and verify that it started.

The server starts **read-only** over stdio. It uses the Proxmox REST API
without SSH or a shell inside the guest. You choose which resources the
agent can see, which changes it can make and when it needs approval.

[Quick start](#quick-start) · [Setup and workflows](docs/setup.md) ·
[18 MCP tools](docs/tools.md) · [Releases](https://github.com/deyna256/proxmox-lxc-mcp/releases)

## Quick start

With **Codex CLI and Docker on Linux amd64**, add this block to
`~/.codex/config.toml`. Docker pulls the published image on first use.

```toml
[mcp_servers.proxmox]
command = "docker"
args = ["run", "--rm", "-i", "-e", "PROXMOX_URL", "-e", "PROXMOX_TOKEN", "ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0"]
env_vars = ["PROXMOX_URL", "PROXMOX_TOKEN"]
startup_timeout_sec = 60
```

Replace the example URL below and run the commands each time you start Codex.
Use the HTTPS origin and a read-only API token with `VM.Audit`.
[Node monitoring](docs/metrics.md) additionally needs `Sys.Audit` on the selected node.
In Bash, enter the token as `user@realm!tokenid=secret` at the hidden prompt.

```bash
export PROXMOX_URL='https://pve.example.org:8006'
read -rsp 'Proxmox API token: ' PROXMOX_TOKEN && echo &&
PROXMOX_TOKEN="$PROXMOX_TOKEN" codex
```

Try this request in Codex.

> List my LXC containers with their IDs, nodes and power states.

[VS Code or Cursor](docs/setup.md#register-vs-code-or-cursor) ·
[Go install](docs/setup.md#go-install) ·
[Linux, macOS and Windows binaries](https://github.com/deyna256/proxmox-lxc-mcp/releases/tag/v0.1.0) ·
[Private CA](docs/setup.md#docker-with-a-private-ca)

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

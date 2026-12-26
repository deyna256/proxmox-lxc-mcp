# proxmox-lxc-mcp

A lightweight, agent-friendly MCP server for managing LXC containers on Proxmox VE.

**Status** — The development build starts an MCP server over stdio. It
supports initialization and tool discovery. The tool list is empty until
the Proxmox integration lands. No credentials are needed.

## Run locally

With Go 1.27 or later, build the executable and check its version.

```sh
go build -o bin/proxmox-lxc-mcp .
./bin/proxmox-lxc-mcp version
```

Set your MCP client's command to the absolute path of the executable.
The default command and `serve` both read MCP requests from stdin, reserve
stdout for protocol messages and exit when stdin closes. Run `help` for
offline usage instructions.

## Project guide

- [Specification and configuration](SPEC.md)
- [MCP tools and examples](docs/tools.md)
- [Architecture and access control](docs/architecture.md)
- [Roadmap](ROADMAP.md)
- [Contributing](CONTRIBUTING.md)

## License

You may use proxmox-lxc-mcp under either the [MIT License](LICENSE-MIT) or the [Apache License 2.0](LICENSE-APACHE), at your option.

SPDX identifier `MIT OR Apache-2.0`.

# proxmox-lxc-mcp

A lightweight, agent-friendly MCP server for managing LXC containers on Proxmox VE.

**Status** — Design stage. No executable is available yet.

The first prototype will use the Proxmox VE API to create, clone, inspect, and resize containers. It will distinguish pending changes from applied changes and let clients check the outcome of a long-running operation after a timeout.

## Project guide

- [Specification and configuration](SPEC.md)
- [MCP tools and examples](docs/tools.md)
- [Architecture and access control](docs/architecture.md)
- [Roadmap](ROADMAP.md)
- [Contributing](CONTRIBUTING.md)

## License

You may use proxmox-lxc-mcp under either the [MIT License](LICENSE-MIT) or the [Apache License 2.0](LICENSE-APACHE), at your option.

SPDX identifier `MIT OR Apache-2.0`.

# proxmox-lxc-mcp

A lightweight, agent-friendly MCP server for managing LXC containers on Proxmox VE.

**Status** — Design stage. No executable is available yet.

The first prototype will use the Proxmox VE API to create, clone, inspect, and resize containers. It will distinguish pending changes from applied changes and let clients check the outcome of a long-running operation after a timeout.

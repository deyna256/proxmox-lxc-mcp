# Roadmap

These milestones describe intended scope. See the [verification report](docs/verification.md) for tested behaviour.

## First working slice

- Start over stdio with a read-only token. Discover placement options,
  list containers and inspect current and pending configuration.
- Preview a Debian container, then create it under an explicit write policy.
  Clone a template, change memory and grow a disk.
- Verify denial before any write, a timeout followed by task lookup and
  recovery from a partially completed operation.

## v0.1.0

- Deliver all 14 [tools](docs/tools.md), presets, official image downloads,
  policy checks, approvals and audit events on Proxmox VE 9.x.
- Support stdio and Streamable HTTP, multiple connections and client roles.
  Include setup, optional client registration and diagnostics.
- Introduce a Justfile and CI with the Go module. Share formatting,
  dependency, lint, unit and integration checks between local runs and CI.
  Schedule dependency and Proxmox schema comparisons.
- Check discovery and tool calls with the Go SDK and MCP Inspector.
  Run end-to-end tests on disposable containers in an isolated cluster
  before release. Verify cleanup and record tested versions.
- Establish repeatable agent scenarios for creation, ambiguous names,
  denied changes and timeout recovery. Check final state independently.
- Publish GoReleaser binaries, checksums, a Docker image and tested setup
  examples. Document limitations by node version and storage backend.

## v0.2.0

- Add read-only node and LXC status and bounded RRD history with explicit
  units and gaps. See the [monitoring contract](docs/metrics.md). Release
  remains pending review and publication; production monitoring is untested.

Defer [MCP Registry publication](docs/registry.md) until a new image
can prove ownership. Use the
[agent comparison](docs/comparison.md) to guide changes to tool context
and request counts while preserving task verification.

## v1.0.0

Keep the [public contracts](docs/compatibility.md) compatible with v0.1.0.
Repeat client and migration checks on the release candidate.

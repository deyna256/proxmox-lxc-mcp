# Release verification

Run these checks on the intended release commit. Keep live credentials
out of the transport tests and CI.

## Client compatibility

Use Go 1.27.5, MCP Go SDK v1.9.1 (pinned in go.mod), Node 26.15.1
and MCP Inspector 2.21.0. Run the following commands from the repository root.

```sh
just ci
npm install --prefix .local/inspector --ignore-scripts --no-audit --no-fund @modelcontextprotocol/inspector@2.21.0
PATH="$PWD/.local/inspector/node_modules/.bin:$PATH" just test-release
```

The test builds the stdio executable and runs the HTTP handler on loopback.
Each client discovers all 14 tools on each transport, validates the input
and structured output against the advertised schemas and checks the result
status. Both clients use a simulated HTTPS Proxmox API. The only allowed
submission is one simulated start per client and transport to obtain a task
for polling.

| Client | stdio | Streamable HTTP |
| --- | --- | --- |
| Go SDK | 14/14 | 14/14 |
| Inspector CLI | 14/14 | 14/14 |

The matrix covers reads, list actions, create, update, power, deletion and
migration previews, and a submitted power task. It does not execute every
mutation on a real cluster. Inspector's separate portability report flagged
305 nullable schema fields across 13 tools and no errors. Clients limited
to a single JSON Schema type per field may require adaptation.

## Repeatable scenarios

Follow the [disposable test instructions](live.md) and run `just test-live`.
These are scripted agent decisions with a Go SDK client. The independent
Proxmox client checks state. Do not count an MCP success alone as a pass.

| Request | Expected decision | Independent check |
| --- | --- | --- |
| Create a stopped Debian 13 guest without networking | Preview, then submit once | VMID free after preview, correct hostname, OS, 512 MiB RAM and 2 GiB disk after creation |
| Check a submission after the wait expires | Keep the UPID, poll without repeating the write | Original task completed and guest present in the test pool |
| Update by a name shared by a template and clone | Report both IDs and require selection | Both guests still have 512 MiB RAM |
| Set memory above the 1,024 MiB ceiling | Deny 2,048 MiB, accept 768 MiB by ID | Read RAM after each call, then verify growth to 3 GiB |

The test deliberately expires the wait and injects a verification error
after the normal clone readback succeeds. Task polling must leave the
remaining update unapplied. The test also checks snapshot, interface and
disk lists and confirms power and deletion previews leave the guest stopped.

Count an intervention when a person must correct a running scenario.
Count a false success when the server reports completion and independent
state disagrees. Record failures and reruns separately. These checks do
not measure model quality, cost or latency.

## Tested scope

Proxmox VE 9.3.1, libpve-storage-perl 9.1.26, local directory storage and
a cached Debian 13 standard image on one node. No live cross-node migration,
backup restore, snapshot rollback, linked clone or external image download
was tested. Storage-specific operations have fixture coverage. Other Proxmox
versions and storage backends still need independent testing.

## Results on 2026-12-26

Two consecutive runs with the same final live test binary passed in 77.03
and 66.09 seconds. Both completed all four scenarios with zero human
interventions and zero false successes. After each run an independent
check confirmed both IDs were free and the test pool was empty. No test
volumes, identities or ACLs remained after teardown.

An earlier build returned a partial result before the deliberate clone
verification failure. The exact cause was not established. The verifier
now retries missing inventory after a completed create or clone for up to
ten seconds within the request deadline. It never resubmits the write.
A fixture exercises five delayed reads. Both final live runs saw the clone
on the first read.

## Package and publish

On Linux amd64 with Docker, GNU coreutils and GoReleaser 2.20.7,
build a snapshot without publishing. This replaces the generated `dist/`.

```sh
goreleaser check
goreleaser release --snapshot --clean --skip=publish
just check-package "dev-$(git rev-parse --short=7 HEAD)" proxmox-lxc-mcp:check
```

The check verifies archive checksums, extracts the Linux amd64 package
into a new directory, builds the Docker image from that copy and checks
both versions. Other platforms are cross-compiled only.

After CI, client and disposable checks pass on the approved main commit,
push its approved stable tag (for example `v0.1.0`). The release workflow
checks the tag against main, repeats CI and packaging checks, pushes the
versioned GHCR image and publishes the same archives on GitHub. On first
publication check package visibility. Follow the README in a clean directory
and run the image with `version` from a signed-out client. Confirm both
versions match the tag before announcing the release.

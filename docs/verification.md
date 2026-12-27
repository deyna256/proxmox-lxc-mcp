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
Each client discovers all 18 tools on each transport, validates the input
and structured output against the advertised schemas and checks the result
status. Both clients use a simulated HTTPS Proxmox API. The only allowed
submission is one simulated start per client and transport to obtain a task
for polling.

| Client | stdio | Streamable HTTP |
| --- | --- | --- |
| Go SDK | 18/18 | 18/18 |
| Inspector CLI | 18/18 | 18/18 |

The matrix includes all four [monitoring tools](metrics.md). Each client
requests current status and RRD history for a node and a container.
These fixtures verify the MCP contract. They do not establish which
metrics a live Proxmox installation collects.

The other cases cover inventory, task polling, and previews of changes
such as creation, migration and deletion. The disposable test below checks
a subset of those operations on Proxmox.

The earlier Inspector portability report for the 14-tool surface flagged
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

## Proxmox VE 8

Keep deployments on 9.x. The server requires a 9.x node to create a
container from an image or clone a template. This check is specific to those operations.
Do not rely on it to prevent other writes on an 8.x node.

### Disposable runs

We ran the [same scenarios](#repeatable-scenarios) on one isolated VM
before and after updating the PVE packages. All runs used directory
storage and the same cached Debian 13.6 standard image. With the server
at `adb0029`, `cluster_info` and an empty `lxc_list` worked on both
versions. Both runs stopped at the `lxc_create` preview, before submission.

To isolate the version check, a test-only build selected `8.4.` instead of
`9.` in image placement and template cloning. No changes were made to
the scenarios or their assertions. These results do not apply to a
released binary.

| PVE manager | pve-container | libpve-storage-perl | Test-only build |
| --- | --- | --- | --- |
| 8.4.0 | 5.2.6 | 8.3.6 | Preview passed. The PVE creation task reported `unsupported debian version '13.6'`. |
| 8.4.21 | 5.3.6 | 8.3.8 | One full pass. The repeat failed to verify the clone. |

On 8.4.21 with 2 GiB of VM memory the clone plan was rejected before
submission. The node reported 554 MiB free after the rejection against
a request for 768 MiB. The test did not capture the precise rejection
reason. After increasing memory to 2,944 MiB, the first run after boot
failed the inventory check. Once the node reported online and storage
was active, the same test passed in 55.50 seconds. This included a full
clone, ambiguous name handling, a denied update, a permitted memory
change and disk growth.

An immediate repeat failed after 31.86 seconds. PVE reported a successful
clone task, but the server could not verify the runtime state on readback.
This happened before the deliberate failure injection. The cause remains
unknown. Keep 8.4.21 unsupported until verification is repeatable.

We stopped the two stock runs and the 8.4.0 experiment after confirming
no guest was created. Independent cleanup checks after all seven runs found
both IDs free, an empty pool and no leftover test volumes, identities or
ACLs. No live migration was attempted.

### API comparison

The [8.x API viewer](https://pve.proxmox.com/pve-docs-8/api-viewer/)
lists 36 of the 37 method and path pairs in [the tracked API surface](../internal/schema/operations.txt).
It has the migration POST but lacks `GET /nodes/{node}/lxc/{vmid}/migrate`.
Without this preflight, `lxc_migrate` cannot confirm the destination,
running state and HA dependencies before submitting a migration.
The 8.x schema also omits fields such as `meta` in LXC configuration
and `uid` in current status. A matching path alone does not establish
compatible behaviour.

To repeat the comparison from the repository root, expect a nonzero
exit from `diff` when the schemas differ.

```sh
mkdir -p .local
curl -fsSL https://pve.proxmox.com/pve-docs-8/api-viewer/apidoc.js -o .local/pve8.js
just schema .local/pve8.js > .local/pve8.txt
grep ' MISSING$' .local/pve8.txt
diff -U0 internal/schema/baseline.txt .local/pve8.txt
```

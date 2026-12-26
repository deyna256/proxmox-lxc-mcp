# Disposable Proxmox test

Run this only from a reviewed checkout on a dedicated Proxmox VE 9 test system.
It creates a stopped Debian 13 container, converts it to a template, makes a
full clone with the same random hostname, changes memory, grows the disk
and deletes both guests. The duplicate name tests that writes require an
unambiguous target. The test verifies both guests after that denial.

Reserve two consecutive free VMIDs exclusively for the run. Use an empty
pool whose name starts with `mcp-`. Provide one storage with rootdir and
vztmpl support, a cached Debian 13 standard image and room for both guests
(2 GiB and 3 GiB plus overhead). The test requests no network interfaces.

Use a short-lived API token with node audit access, datastore use and pool
audit plus guest allocation, audit, configuration, template and clone rights
in the test pool. The token must see all pool members. Inject `PROXMOX_TOKEN`
privately as `user@realm!tokenid=secret`. Never use production credentials,
pass a secret on the command line or expose it to pull request jobs.

```sh
export PROXMOX_URL=https://pve.example.org:8006
export PROXMOX_CA_FILE=/path/to/cluster-ca.pem
export LIVE_NODE=pve LIVE_STORAGE=local LIVE_POOL=mcp-test LIVE_VMID=920100
LIVE_CONFIRM=disposable just test-live
```

The test checks the preview and reads the resulting configuration directly
from Proxmox. It expires a wait after submission, then recovers the real task
through MCP. To exercise a partial result deterministically, the test calls
the write handler directly and injects a verification error after successful
clone readback. Polling must leave the memory change pending. The test checks
the specific denial for an over-limit update before applying a permitted one.
It lists snapshots, disks and interfaces and previews start and deletion.
Neither guest should run. See the [verification report](verification.md).

Cleanup uses a separate deadline even after assertion failures. It checks
the random hostname, node, pool, VMID and stopped, unlocked state before
deletion. After interruption or uncertain cleanup, inspect tasks, both IDs,
pool members and storage volumes before reusing IDs. Revoke the token after
the run. Remove any temporary ACLs, user, role and pool you created.

Record only sanitized results, including the PVE version, storage package
version and storage type printed by the test. A pass on one backend does
not establish compatibility with others.

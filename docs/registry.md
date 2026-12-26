# MCP Registry distribution

**Defer publication for v0.1.0.** The released image works with a local
stdio client, but lacks the ownership label required by the official MCP
Registry. Keep using the [release archives or Docker](../README.md#installation-options).
Do not replace an existing release to add the label.

## Release evidence

- The [v0.1.0 release](https://github.com/deyna256/proxmox-lxc-mcp/releases/tag/v0.1.0)
  contains checksums and six native archives covering Linux, macOS and
  Windows on amd64 and arm64. The Registry has no generic tar.gz or zip
  package type. An MCPB listing would require a separate bundle and its
  SHA-256 hash.
- [OCI packages](https://modelcontextprotocol.io/registry/package-types)
  support GHCR. An anonymous pull of `ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0`
  resolved to `sha256:ebcfcf3f4a1088d0ad14044b5a55c5a541f978009a7e106fd9a52a812da4d083`.
  This Linux amd64 image has only the `org.opencontainers.image.source`
  label. Its manifest also lacks the required annotation.
- With [GitHub authentication](https://modelcontextprotocol.io/registry/authentication),
  the proposed name is `io.github.deyna256/proxmox-lxc-mcp`. The publisher
  must control the namespace and the image must identify the same server.
  We did not log in, reserve the name or submit a listing.

## Metadata check

This example passed the linked JSON Schema using Python's
`jsonschema.validate`. Schema validation alone does not check the image
or publisher. The identifier includes the release tag. The server version
omits the leading `v`. The client supplies credentials at runtime.

```json
{
  "$schema": "https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json",
  "name": "io.github.deyna256/proxmox-lxc-mcp",
  "description": "Manage Proxmox VE 9.x LXC containers over stdio on Linux amd64",
  "repository": {
    "url": "https://github.com/deyna256/proxmox-lxc-mcp",
    "source": "github"
  },
  "version": "0.1.0",
  "packages": [{
    "registryType": "oci",
    "identifier": "ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0",
    "transport": {"type": "stdio"},
    "environmentVariables": [
      {"name": "PROXMOX_URL", "description": "Proxmox HTTPS origin", "isRequired": true},
      {"name": "PROXMOX_TOKEN", "description": "Proxmox API token", "isRequired": true, "isSecret": true}
    ]
  }]
}
```

To repeat with curl and uv, save the example as `server.json` and run
these commands in the same directory.

```bash
curl -fsSL https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json -o schema.json &&
uv run --no-project --with jsonschema python - <<'PYTHON'
import json
from pathlib import Path
import jsonschema

server = json.loads(Path("server.json").read_text())
schema = json.loads(Path("schema.json").read_text())
jsonschema.validate(server, schema)
PYTHON
```

## Clean client check

This checks direct installation from GHCR and MCP discovery. It does not
test installation through a live Registry listing or access to Proxmox.
Use Bash on Linux amd64 with Docker, Node.js 26.15.1 and npm. Save the
following as `client.json` in a new directory. Docker may reuse cached
layers. The temporary client profile
contains only synthetic credentials and the container has no network.

```json
{
  "mcpServers": {
    "lxc": {
      "command": "docker",
      "args": [
        "run", "--rm", "-i", "--network", "none",
        "-e", "PROXMOX_URL", "-e", "PROXMOX_TOKEN",
        "ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0"
      ],
      "env": {
        "PROXMOX_URL": "https://pve.invalid:8006",
        "PROXMOX_TOKEN": "test@pve!id=fixture"
      }
    }
  }
}
```

Run in the same directory. The subshell keeps the temporary settings local.

```bash
(
set -eu
export HOME="$PWD/home" DOCKER_CONFIG="$PWD/home"
mkdir -p "$HOME"
image=ghcr.io/deyna256/proxmox-lxc-mcp:v0.1.0
docker pull "$image"
docker image inspect "$image" --format '{{.Os}}/{{.Architecture}} {{json .Config.Labels}}'
docker manifest inspect "$image"
docker run --rm --network none "$image" version
npm install --prefix . --ignore-scripts --no-audit --no-fund @modelcontextprotocol/inspector@2.21.0
./node_modules/.bin/mcp-inspector --cli --config client.json --server lxc --method tools/list
)
```

The binary reported `proxmox-lxc-mcp 0.1.0`. Inspector initialized the
server and listed nine read-only tools including `lxc_list`, `lxc_get`
and `task_get`. Its schema portability check reported 159 warnings across
eight tools and zero errors. Clients with stricter schemas may need
additional testing.

## Revisit for a future release

Prefer OCI to adding another package format. Build a new image with
`LABEL io.modelcontextprotocol.server.name="io.github.deyna256/proxmox-lxc-mcp"`.
Verify the label and anonymous pull against the published digest. Update
both versions in the example and recheck the [current publishing guide](https://modelcontextprotocol.io/registry/quickstart).
Before publishing, confirm the namespace with the maintainer and repeat
discovery in a client that consumes Registry metadata. Check that the
client prompts for the token as a secret and passes both variables to
Docker. Keep native installation instructions for other platforms.

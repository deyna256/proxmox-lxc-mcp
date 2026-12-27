default:
    @just --list

build:
    go build -o bin/proxmox-lxc-mcp .

format $mode="":
    #!/usr/bin/env bash
    set -euo pipefail
    case "$mode" in
      "") flag=-w ;;
      --check) flag=-l ;;
      *) exit 2 ;;
    esac
    files=$(git ls-files -z --cached --others --exclude-standard -- '*.go' |
      while IFS= read -r -d '' file; do
        if [[ -f "$file" ]]; then printf '%s\0' "$file"; fi
      done | xargs -0 -r gofmt "$flag" --)
    if [[ -n "$files" ]]; then
      echo "Run just format to format these files:"
      echo "$files"
      exit 1
    fi

deps $mode="":
    #!/usr/bin/env bash
    set -eu
    case "$mode" in
      "") go mod tidy ;;
      --check) go mod tidy -diff ;;
      *) exit 2 ;;
    esac
    go mod verify

lint:
    go vet ./...

test-unit:
    go test -short ./...

test-integration:
    go test -count=1 -run '^Test(Stdio|ClusterInfo|Monitoring|MonitoringAccess|MonitoringBounds|MonitoringStatusData|LXC|Task|TaskWait|Create|Clone|Update|Lifecycle|Disk|Network|Snapshot|Backup|Template|Migrate|HTTP|Doctor|ResizeApproval)$' ./...

test:
    go test -count=1 ./...

ci: (format "--check") (deps "--check") lint test

test-live:
    #!/usr/bin/env bash
    case "${PROXMOX_CA_FILE:-}" in
      ""|/*) ;;
      *) export PROXMOX_CA_FILE="$PWD/$PROXMOX_CA_FILE" ;;
    esac
    go test -tags live -count=1 -timeout 11m -run '^TestLive$' -v ./internal/server

# Render a public API viewer file without executing it.
schema $file:
    go run ./internal/schema < "$file"

# Show only changed fields. A diff or an upstream failure exits nonzero.
schema-check:
    #!/usr/bin/env bash
    set -euo pipefail
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    curl -fsS --max-time 60 --max-filesize 16777216 --retry 2 \
      https://pve.proxmox.com/pve-docs/api-viewer/apidoc.js -o "$tmp/apidoc.js"
    just schema "$tmp/apidoc.js" > "$tmp/current"
    diff -U0 --label baseline --label upstream internal/schema/baseline.txt "$tmp/current"

# Requires MCP Inspector on PATH. Uses local fixtures only.
test-release:
    go test -tags release -count=1 -timeout 4m -run '^TestRelease$' -v ./internal/server

# Check the release archives and build the image from the Linux amd64 archive.
check-package version image:
    #!/usr/bin/env bash
    set -euo pipefail
    tmp=$(mktemp -d)
    trap 'rm -rf "$tmp"' EXIT
    (cd dist && sha256sum -c checksums.txt)
    tar -xzf "dist/proxmox-lxc-mcp_{{version}}_linux_amd64.tar.gz" -C "$tmp"
    expected="proxmox-lxc-mcp {{version}}"
    test "$("$tmp/proxmox-lxc-mcp" version)" = "$expected"
    docker build -f Dockerfile -t "{{image}}" "$tmp"
    test "$(docker run --rm "{{image}}" version)" = "$expected"

default:
    @just --list

build:
    go build -o bin/proxmox-lxc-mcp .

format $mode="":
    #!/usr/bin/env bash
    set -eu
    case "$mode" in
      "") go fmt ./... ;;
      --check)
        files=$(gofmt -l .)
        if [[ -n "$files" ]]; then
          echo "Run just format to format these files:"
          echo "$files"
          exit 1
        fi ;;
      *) exit 2 ;;
    esac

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
    go test -count=1 -run '^TestStdio$' ./...

test:
    go test -count=1 ./...

ci: (format "--check") (deps "--check") lint test

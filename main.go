package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const name = "proxmox-lxc-mcp"

var version = "dev"

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	const usage = "Usage: " + name + " [serve [--config FILE]|help|version]"
	var path string
	if len(args) == 3 && args[0] == "serve" && args[1] == "--config" && args[2] != "" {
		path = args[2]
	} else if len(args) > 1 {
		return fmt.Errorf("unexpected arguments\n%s", usage)
	}
	if len(args) == 1 {
		switch args[0] {
		case "help", "--help", "-h":
			_, err := fmt.Fprintln(out, usage+"\n\nStart the MCP server with serve or no arguments. Defaults to stdio.")
			return err
		case "version", "--version":
			_, err := fmt.Fprintln(out, name, version)
			return err
		case "serve":
		default:
			return fmt.Errorf("unknown command %q\n%s", args[0], usage)
		}
	}
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	if cfg.HTTP != nil {
		return serveHTTP(ctx, cfg)
	}
	server, closeServer, err := newServer(cfg)
	if err != nil {
		return err
	}
	defer closeServer()
	return server.Run(ctx, &mcp.StdioTransport{})
}

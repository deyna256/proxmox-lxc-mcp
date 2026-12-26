package server

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const name = "proxmox-lxc-mcp"

// Run handles one invocation of the MCP server or its setup commands.
func Run(ctx context.Context, args []string, version string, out io.Writer) error {
	const usage = "Usage: " + name + " [serve|init|doctor] [--config FILE] or help|version"
	command, path := "serve", ""
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	if len(args) == 0 {
		switch command {
		case "help", "--help", "-h":
			_, err := fmt.Fprintln(out, usage+"\n\nStart the MCP server with serve or no arguments. Defaults to stdio.\ndoctor checks Proxmox access. init also offers MCP client registration.")
			return err
		case "version", "--version":
			_, err := fmt.Fprintln(out, name, version)
			return err
		}
	}
	switch command {
	case "serve", "doctor", "init":
		if len(args) == 2 && args[0] == "--config" && args[1] != "" {
			path = args[1]
		} else if len(args) != 0 {
			return fmt.Errorf("unexpected arguments\n%s", usage)
		}
	default:
		return fmt.Errorf("unknown command or arguments\n%s", usage)
	}
	cfg, err := loadConfig(path)
	if err != nil {
		return err
	}
	cfg.version = version
	if command != "serve" {
		if err := doctor(ctx, cfg, out); err != nil {
			return err
		}
		if command == "init" {
			return setup(cfg, path, os.Stdin, out)
		}
		return nil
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

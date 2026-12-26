package main

import (
	"context"
	"fmt"
	"os"

	"github.com/deyna256/proxmox-lxc-mcp/internal/server"
)

var version = "dev"

func main() {
	if err := server.Run(context.Background(), os.Args[1:], version, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

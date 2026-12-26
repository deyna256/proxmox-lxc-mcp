package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type clusterArgs struct {
	Connection string `json:"connection,omitempty" jsonschema:"Connection name. Required when more than one is configured."`
	Node       string `json:"node,omitempty" jsonschema:"Restrict discovery to this exact online node name."`
}

func newServer(cfg config) (*mcp.Server, func(), error) {
	server := mcp.NewServer(&mcp.Implementation{Name: name, Version: version}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	clients := make(map[string]pve.Client)
	closeServer := func() {
		for _, c := range clients {
			c.Close()
		}
	}
	for name, c := range cfg.Connections {
		client, err := openClient(c)
		if err != nil {
			closeServer()
			return nil, nil, err
		}
		clients[name] = client
	}
	if len(clients) == 0 {
		return server, closeServer, nil
	}
	names := slices.Sorted(maps.Keys(clients))
	presets := slices.Sorted(maps.Keys(cfg.Presets))
	tool := &mcp.Tool{
		Name:        "cluster_info",
		Description: "List online nodes, capacity, active storage, bridges, pools and preset names for one Proxmox connection.",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
	}
	mcp.AddTool(server, tool, func(ctx context.Context, _ *mcp.CallToolRequest, args clusterArgs) (*mcp.CallToolResult, inventory, error) {
		if args.Connection == "" && len(names) == 1 {
			args.Connection = names[0]
		}
		client, ok := clients[args.Connection]
		if !ok {
			return nil, inventory{}, errors.New("select a configured connection: " + strings.Join(names, ", "))
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		info, err := discover(ctx, client, cfg.Connections[args.Connection], args.Node)
		if err != nil {
			return nil, inventory{}, err
		}
		info.Connection = args.Connection
		info.Presets = append([]string{}, presets...)
		return nil, info, nil
	})
	return server, closeServer, nil
}

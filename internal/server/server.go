package server

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"

	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type clusterArgs struct {
	Connection string `json:"connection,omitempty" jsonschema:"Connection name. Required when more than one is configured."`
	Node       string `json:"node,omitempty" jsonschema:"Restrict results to this exact node name."`
}

func (a clusterArgs) connectionName() string { return a.Connection }

type target struct {
	name   string
	client pve.Client
	gate   *writeGate
}

func newServer(cfg config) (*mcp.Server, func(), error) {
	server := mcp.NewServer(&mcp.Implementation{Name: name, Version: cfg.version}, &mcp.ServerOptions{
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	audit, closeAudit, err := auditOutput(cfg.Audit.Destination)
	if err != nil {
		return nil, nil, err
	}
	gate := &writeGate{cfg: &cfg, audit: audit}
	clients := make(map[string]target)
	closeServer := func() {
		closeAudit()
		for _, c := range clients {
			c.client.Close()
		}
	}
	for name, c := range cfg.Connections {
		client, err := openClient(c)
		if err != nil {
			closeServer()
			return nil, nil, err
		}
		clients[name] = target{name: name, client: client, gate: gate}
	}
	if len(clients) == 0 {
		return server, closeServer, nil
	}
	presets := slices.Sorted(maps.Keys(cfg.Presets))
	registerRead(server, clients, "cluster_info", "List online nodes, capacity, active storage, bridges, pools and preset names for one Proxmox connection.", func(ctx context.Context, t target, args clusterArgs) (inventory, error) {
		conn, err := t.gate.cfg.connection(t.name)
		if err != nil {
			return inventory{}, err
		}
		info, err := proxmox.Discover(ctx, t.client, conn.Scope, args.Node)
		if err != nil {
			return inventory{}, err
		}
		return inventory{
			Status: "completed", Connection: t.name, Presets: append([]string{}, presets...),
			Nodes: info.Nodes, Pools: info.Pools,
		}, nil
	})
	registerRead(server, clients, "lxc_list", "List visible LXC containers by VMID. Filter by name pattern, node, pool, status or tag before paging.", listLXC)
	registerRead(server, clients, "lxc_get", "Read runtime status, current settings and pending changes for one exact VMID or hostname.", getLXC)
	registerRead(server, clients, "node_status", "Read current CPU, RAM and root filesystem usage and capacities for one visible online node.", nodeStatus)
	registerRead(server, clients, "node_metrics", "Read bounded node RRD history. Missing values remain absent; network values are rates.", nodeMetrics)
	registerRead(server, clients, "lxc_status", "Read current usage, capacities and cumulative IO counters for one visible container.", lxcStatus)
	registerRead(server, clients, "lxc_metrics", "Read bounded container RRD history. Missing values remain absent; IO values are rates.", lxcMetrics)
	writable := policy.Writable(cfg.Mode)
	if cfg.caller == "" || writable {
		registerRead(server, clients, "task_get", "Check one Proxmox task once. Never resume or retry an operation.", getTask)
	}
	effects := make(map[string]string, len(powerActions))
	for action, change := range powerActions {
		effects[action] = change.effect
	}
	if err := errors.Join(
		registerGroup(server, clients, cfg, "lxc_disk", diskActions, diskTool),
		registerGroup(server, clients, cfg, "lxc_network", networkActions, changeNetworks),
		registerGroup(server, clients, cfg, "lxc_snapshot", snapshotActions, snapshotTool),
		registerGroup(server, clients, cfg, "lxc_template", templateActions, templateTool),
		registerGroup(server, clients, cfg, "lxc_backup", backupActions, backupTool),
		registerGroup(server, clients, cfg, "lxc_power", effects, powerTool),
	); err != nil {
		closeServer()
		return nil, nil, err
	}
	if writable {
		registerTool(server, clients, &mcp.Tool{Name: "lxc_migrate", Description: "Move a guest to another node in this cluster. Running guests require restart=true and incur downtime.", Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)}}, migrateTool)
		registerTool(server, clients, &mcp.Tool{Name: "lxc_delete", Description: "Permanently remove a stopped container and its managed disks. Preserve separate backups.", Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)}}, deleteTool)
		registerTool(server, clients, &mcp.Tool{Name: "lxc_update", Description: "Change only supplied container settings. Report pending changes without restarting.", Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true)}}, updateTool)
		tool := &mcp.Tool{Name: "lxc_create", Description: "Create a container from an OS image or clone a template. Use dry_run to preview placement and downloads.", Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false)}}
		registerTool(server, clients, tool, func(ctx context.Context, t target, req *mcp.CallToolRequest, args createArgs) (*mcp.CallToolResult, writeResult, error) {
			return t.write(ctx, req, &creation{target: t, args: args}, args.writeOptions)
		})
	}
	server.RemoveTools(cfg.DisabledTools...)
	return server, closeServer, nil
}

func registerRead[In interface{ connectionName() string }, Out any](server *mcp.Server, clients map[string]target, name, description string, read func(context.Context, target, In) (Out, error)) {
	tool := &mcp.Tool{Name: name, Description: description, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}
	registerTool(server, clients, tool, func(ctx context.Context, t target, _ *mcp.CallToolRequest, args In) (*mcp.CallToolResult, Out, error) {
		ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		out, err := read(ctx, t, args)
		if failure, ok := any(out).(interface{ failed() bool }); ok && failure.failed() {
			return toolFailure(out)
		}
		return nil, out, err
	})
}

func registerGroup[In interface{ connectionName() string }, Out any](server *mcp.Server, clients map[string]target, cfg config, name string, descriptions map[string]string, call func(context.Context, target, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error)) error {
	tool, err := groupDefinition[In](cfg, name, descriptions)
	if err != nil || tool == nil {
		return err
	}
	registerTool(server, clients, tool, call)
	return nil
}

func registerTool[In interface{ connectionName() string }, Out any](server *mcp.Server, clients map[string]target, tool *mcp.Tool, call func(context.Context, target, *mcp.CallToolRequest, In) (*mcp.CallToolResult, Out, error)) {
	names := slices.Sorted(maps.Keys(clients))
	mcp.AddTool(server, tool, func(ctx context.Context, req *mcp.CallToolRequest, args In) (*mcp.CallToolResult, Out, error) {
		key := args.connectionName()
		if key == "" && len(names) == 1 {
			key = names[0]
		}
		t, ok := clients[key]
		if !ok {
			var zero Out
			return nil, zero, errors.New("select a configured connection: " + strings.Join(names, ", "))
		}
		return call(ctx, t, req, args)
	})
}

// Returning a Go error would discard structured recovery information.
func toolFailure[T any](out T) (*mcp.CallToolResult, T, error) {
	body, err := json.Marshal(out)
	if err != nil {
		return nil, out, err
	}
	return &mcp.CallToolResult{IsError: true, StructuredContent: out, Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, out, nil
}

func groupDefinition[T any](cfg config, tool string, descriptions map[string]string) (*mcp.Tool, error) {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		return nil, err
	}
	action := schema.Properties["action"]
	var effects []string
	readOnly, destructive := true, false
	for _, name := range slices.Sorted(maps.Keys(descriptions)) {
		key := tool + "." + name
		rule, ok := policy.Lookup(key)
		if !ok || policy.Applies(cfg.DisabledTools, key) || !policy.Writable(cfg.Mode) && !rule.ReadOnly {
			continue
		}
		action.Enum = append(action.Enum, name)
		effects = append(effects, name+" ("+descriptions[name]+")")
		readOnly = readOnly && rule.ReadOnly
		// Restore can overwrite a guest even when archive deletion is disabled.
		destructive = destructive || rule.Disruptive || key == "lxc_backup.restore"
	}
	if len(effects) == 0 {
		return nil, nil
	}
	return &mcp.Tool{Name: tool, Description: "Choose an action. " + strings.Join(effects, ", ") + ".", InputSchema: schema, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: readOnly, DestructiveHint: new(destructive)}}, nil
}

func pageLimit(requested *int, offset int) (int, bool) {
	limit := value(requested, 50)
	return limit, limit >= 1 && limit <= 200 && offset >= 0
}

// Callers validate offset and limit before fetching the inventory.
func resultPage[T any](items []T, offset, limit int) (*[]T, int) {
	items = items[min(offset, len(items)):]
	if len(items) <= limit {
		return &items, 0
	}
	items = items[:limit]
	return &items, offset + limit
}

// Package proxmox reads cluster resources visible to the caller.
package proxmox

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/pools"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
)

type Inventory struct {
	Nodes []Node
	Pools []string
}

type Node struct {
	Name         string    `json:"name"`
	Version      string    `json:"version"`
	Cores        int       `json:"cores,omitempty"`
	Memory       int64     `json:"memory_bytes,omitempty"`
	Used         *int64    `json:"used_memory_bytes,omitempty"`
	Storages     []Storage `json:"storages"`
	Bridges      []string  `json:"bridges"`
	Capabilities struct {
		RootFS    bool `json:"rootfs_storage"`
		Templates bool `json:"template_storage"`
	} `json:"capabilities"`
}

type Storage struct {
	Shared    bool     `json:"shared"`
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Content   []string `json:"content"`
	Available int64    `json:"available_bytes"`
}

// Discover returns online nodes and pools within the supplied scope.
func Discover(ctx context.Context, client pve.Client, scope policy.Scope, filter string) (Inventory, error) {
	api := nodes.New(client)
	items, err := OnlineNodes(ctx, api, scope.Nodes, filter)
	if err != nil {
		return Inventory{}, err
	}
	for i := range items {
		if err := items[i].inspect(ctx, api, scope); err != nil {
			return Inventory{}, err
		}
	}
	groups, err := VisiblePools(ctx, client, scope.Pools)
	if err != nil {
		return Inventory{}, err
	}
	return Inventory{Nodes: items, Pools: groups}, nil
}

func VisiblePools(ctx context.Context, client pve.Client, allowed policy.Allowlist) ([]string, error) {
	result := []string{}
	if allowed.DeniesAll() {
		return result, nil
	}
	groups, err := pools.New(client).ListPools(ctx, nil)
	if err != nil {
		return nil, errors.New("cannot list pools, check pool access")
	}
	for _, row := range *groups {
		var p struct{ PoolID string }
		if json.Unmarshal(row, &p) != nil || p.PoolID == "" {
			return nil, errors.New("invalid pool response")
		}
		if allowed.Allows(p.PoolID) {
			result = append(result, p.PoolID)
		}
	}
	return result, nil
}

func (n *Node) inspect(ctx context.Context, api nodes.Service, scope policy.Scope) error {
	v, err := api.ListVersion(ctx, n.Name)
	if err != nil || v.Version == "" {
		return errors.New("cannot read node version")
	}
	n.Version = v.Version
	if err := n.InspectStorage(ctx, api, scope.Storages); err != nil {
		return err
	}
	return n.InspectBridges(ctx, api, scope.Bridges)
}

// InspectBridges replaces the list of visible active bridges.
func (n *Node) InspectBridges(ctx context.Context, api nodes.Service, allowed policy.Allowlist) error {
	n.Bridges = []string{}
	if allowed.DeniesAll() {
		return nil
	}
	links, err := api.ListNetwork(ctx, n.Name, nil)
	if err != nil {
		return errors.New("cannot list network interfaces, check node access")
	}
	for _, row := range *links {
		var link struct {
			Iface, Type string
			Active      pve.PVEBool
		}
		if json.Unmarshal(row, &link) != nil || link.Iface == "" {
			return errors.New("invalid network response")
		}
		if (link.Type == "bridge" || link.Type == "OVSBridge") && link.Active.Bool() && allowed.Allows(link.Iface) {
			n.Bridges = append(n.Bridges, link.Iface)
		}
	}
	return nil
}

// InspectStorage refreshes both the storage list and its capabilities.
func (n *Node) InspectStorage(ctx context.Context, api nodes.Service, allowedStores policy.Allowlist) error {
	n.Storages = []Storage{}
	n.Capabilities.RootFS, n.Capabilities.Templates = false, false
	if allowedStores.DeniesAll() {
		return nil
	}

	stores, err := api.ListStorage(ctx, n.Name, nil)
	if err != nil {
		return errors.New("cannot list node storage, check storage access")
	}
	for _, row := range *stores {
		var s struct {
			Storage, Type, Content  string
			Active, Enabled, Shared pve.PVEBool
			Avail                   int64
		}
		if json.Unmarshal(row, &s) != nil || s.Storage == "" {
			return errors.New("invalid storage response")
		}
		if !s.Active.Bool() || !s.Enabled.Bool() || !allowedStores.Allows(s.Storage) {
			continue
		}
		content := strings.Split(s.Content, ",")
		n.Capabilities.RootFS = n.Capabilities.RootFS || slices.Contains(content, "rootdir")
		n.Capabilities.Templates = n.Capabilities.Templates || slices.Contains(content, "vztmpl")
		n.Storages = append(n.Storages, Storage{Name: s.Storage, Shared: s.Shared.Bool(), Type: s.Type, Content: content, Available: s.Avail})
	}
	return nil
}

// OnlineNodes returns identity and capacity only. Use Discover to include
// versions, storage, bridges and pools.
func OnlineNodes(ctx context.Context, api nodes.Service, allowed policy.Allowlist, filter string) ([]Node, error) {
	items := []Node{}
	rows, err := api.ListNodes(ctx)
	if err != nil {
		return nil, errors.New("cannot list nodes, check TLS, credentials and access")
	}
	for _, row := range *rows {
		var item struct {
			Node, Status string
			MaxCPU       int
			MaxMem       int64
			Mem          *int64
		}
		if json.Unmarshal(row, &item) != nil || item.Node == "" {
			return nil, errors.New("invalid node response")
		}
		if item.Status != "online" || !allowed.Allows(item.Node) || filter != "" && item.Node != filter {
			continue
		}
		n := Node{Name: item.Node, Cores: item.MaxCPU, Memory: item.MaxMem, Used: item.Mem}
		items = append(items, n)
	}
	if filter != "" && len(items) == 0 {
		return nil, errors.New("node unavailable, omit node to list eligible nodes")
	}
	return items, nil
}

// Stores returns matching storage names with at least the required free bytes.
func (n Node) Stores(kind, want string, required int64) []string {
	var result []string
	for _, s := range n.Storages {
		if (want == "" || s.Name == want) && s.Available >= required && slices.Contains(s.Content, kind) {
			result = append(result, s.Name)
		}
	}
	return result
}

func (n Node) Fits(cores, memoryMiB int) bool {
	return n.Cores > 0 && n.Cores >= cores && n.Used != nil && *n.Used >= 0 && n.Memory >= *n.Used && (n.Memory-*n.Used)>>20 >= int64(memoryMiB)
}

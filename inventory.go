package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/pools"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
)

type inventory struct {
	Status     string     `json:"status"`
	Connection string     `json:"connection"`
	Nodes      []nodeInfo `json:"nodes"`
	Pools      []string   `json:"pools"`
	Presets    []string   `json:"presets"`
}

type nodeInfo struct {
	Name         string        `json:"name"`
	Version      string        `json:"version"`
	Cores        int           `json:"cores,omitempty"`
	Memory       int64         `json:"memory_bytes,omitempty"`
	Used         *int64        `json:"used_memory_bytes,omitempty"`
	Storages     []storageInfo `json:"storages"`
	Bridges      []string      `json:"bridges"`
	Capabilities struct {
		RootFS    bool `json:"rootfs_storage"`
		Templates bool `json:"template_storage"`
	} `json:"capabilities"`
}

type storageInfo struct {
	Name      string   `json:"name"`
	Type      string   `json:"type"`
	Content   []string `json:"content"`
	Available int64    `json:"available_bytes"`
}

func openClient(c connection) (pve.Client, error) {
	host, port, err := endpoint(c.URL)
	if err != nil {
		return nil, err
	}
	client, err := pve.NewClient(pve.Options{
		Host: host, Port: port, Protocol: "https", ExecutionMode: pve.ExecutionModeRemote,
		APIToken: c.Token, Timeout: 15 * time.Second,
		SSLOptions:    &pve.SSLOptions{VerifyMode: pve.SSLVerifyFull, VerifyHostname: true, CACert: c.CAFile},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
	if err != nil {
		return nil, errors.New("cannot initialize Proxmox client, check connection and CA file")
	}
	return client, nil
}

func allowed(list []string, name string) bool { return list == nil || slices.Contains(list, name) }

func discover(ctx context.Context, client pve.Client, c connection, filter string) (inventory, error) {
	result := inventory{Status: "completed", Nodes: []nodeInfo{}, Pools: []string{}}
	api := nodes.New(client)
	rows, err := api.ListNodes(ctx)
	if err != nil {
		return inventory{}, errors.New("cannot list nodes, check TLS, credentials and access")
	}
	for _, row := range *rows {
		var item struct {
			Node, Status string
			MaxCPU       int
			MaxMem       int64
			Mem          *int64
		}
		if json.Unmarshal(row, &item) != nil || item.Node == "" {
			return inventory{}, errors.New("invalid node response")
		}
		if item.Status != "online" || !allowed(c.Nodes, item.Node) || filter != "" && item.Node != filter {
			continue
		}
		n := nodeInfo{Name: item.Node, Cores: item.MaxCPU, Memory: item.MaxMem, Used: item.Mem, Storages: []storageInfo{}, Bridges: []string{}}
		if err := n.inspect(ctx, api, c); err != nil {
			return inventory{}, err
		}
		result.Nodes = append(result.Nodes, n)
	}
	if filter != "" && len(result.Nodes) == 0 {
		return inventory{}, errors.New("node unavailable, omit node to list eligible nodes")
	}
	if c.Pools != nil && len(c.Pools) == 0 {
		return result, nil
	}
	groups, err := pools.New(client).ListPools(ctx, nil)
	if err != nil {
		return inventory{}, errors.New("cannot list pools, check pool access")
	}
	for _, row := range *groups {
		var p struct{ PoolID string }
		if json.Unmarshal(row, &p) != nil || p.PoolID == "" {
			return inventory{}, errors.New("invalid pool response")
		}
		if allowed(c.Pools, p.PoolID) {
			result.Pools = append(result.Pools, p.PoolID)
		}
	}
	return result, nil
}

func (n *nodeInfo) inspect(ctx context.Context, api nodes.Service, c connection) error {
	v, err := api.ListVersion(ctx, n.Name)
	if err != nil || v.Version == "" {
		return errors.New("cannot read node version")
	}
	n.Version = v.Version
	if err := n.inspectStorage(ctx, api, c.Storages); err != nil {
		return err
	}
	if c.Bridges != nil && len(c.Bridges) == 0 {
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
		if (link.Type == "bridge" || link.Type == "OVSBridge") && link.Active.Bool() && allowed(c.Bridges, link.Iface) {
			n.Bridges = append(n.Bridges, link.Iface)
		}
	}
	return nil
}

func (n *nodeInfo) inspectStorage(ctx context.Context, api nodes.Service, allowedStores []string) error {
	if allowedStores != nil && len(allowedStores) == 0 {
		return nil
	}

	stores, err := api.ListStorage(ctx, n.Name, nil)
	if err != nil {
		return errors.New("cannot list node storage, check storage access")
	}
	for _, row := range *stores {
		var s struct {
			Storage, Type, Content string
			Active, Enabled        pve.PVEBool
			Avail                  int64
		}
		if json.Unmarshal(row, &s) != nil || s.Storage == "" {
			return errors.New("invalid storage response")
		}
		if !s.Active.Bool() || !s.Enabled.Bool() || !allowed(allowedStores, s.Storage) {
			continue
		}
		content := strings.Split(s.Content, ",")
		n.Capabilities.RootFS = n.Capabilities.RootFS || slices.Contains(content, "rootdir")
		n.Capabilities.Templates = n.Capabilities.Templates || slices.Contains(content, "vztmpl")
		n.Storages = append(n.Storages, storageInfo{Name: s.Storage, Type: s.Type, Content: content, Available: s.Avail})
	}
	return nil
}

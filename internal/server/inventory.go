package server

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
)

type inventory struct {
	Status     string         `json:"status"`
	Connection string         `json:"connection"`
	Nodes      []proxmox.Node `json:"nodes"`
	Pools      []string       `json:"pools"`
	Presets    []string       `json:"presets"`
}

func openClient(c connection) (pve.Client, error) {
	client, err := pve.NewClient(pve.Options{
		Host: c.URL.host, Port: c.URL.port, Protocol: "https", ExecutionMode: pve.ExecutionModeRemote,
		APIToken: c.Token, Timeout: 15 * time.Second,
		SSLOptions:    &pve.SSLOptions{VerifyMode: pve.SSLVerifyFull, VerifyHostname: true, CACert: c.CAFile},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
	if err != nil {
		return nil, errors.New("cannot initialize Proxmox client, check connection and CA file")
	}
	return client, nil
}

func (t target) storageNode(ctx context.Context, node, storage, kind string) (proxmox.Node, error) {
	c := t.gate.cfg.Connections[t.name]
	api := nodes.New(t.client)
	items, err := proxmox.OnlineNodes(ctx, api, c.Nodes, node)
	if err != nil || len(items) != 1 {
		return proxmox.Node{}, errors.New("select one online node")
	}
	n := items[0]
	if err := n.InspectStorage(ctx, api, c.Storages); err != nil {
		return proxmox.Node{}, err
	}
	if len(n.Stores(kind, storage, 0)) == 0 {
		return proxmox.Node{}, errors.New("no eligible storage for requested content")
	}
	return n, nil
}

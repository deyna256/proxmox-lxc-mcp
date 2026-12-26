package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/access"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
	pveerrors "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/errors"
)

func doctor(ctx context.Context, cfg config, out io.Writer) error {
	if len(cfg.Connections) == 0 {
		return errors.New("set PROXMOX_URL and PROXMOX_TOKEN or pass --config FILE")
	}
	if h := cfg.HTTP; h != nil && h.TLSCert != "" {
		if _, err := tls.LoadX509KeyPair(h.TLSCert, h.TLSKey); err != nil {
			return errors.New("check HTTP TLS certificate and private key")
		}
	}
	fmt.Fprintf(out, "Configuration OK (%s, %s)\n", cfg.Transport, cfg.Mode)
	var failures []error
	for _, id := range slices.Sorted(maps.Keys(cfg.Connections)) {
		fmt.Fprintf(out, "Connection %q\n", id)
		if err := checkConnection(ctx, cfg.Connections[id], out); err != nil {
			failures = append(failures, fmt.Errorf("connection %q: %w", id, err))
		}
	}
	return errors.Join(failures...)
}

func checkConnection(ctx context.Context, c connection, out io.Writer) error {
	client, err := openClient(c)
	if err != nil {
		return err
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(pve.WithRetries(ctx, 0), defaultTimeout)
	defer cancel()
	raw, err := access.New(client).ListPermissions(ctx, nil)
	switch {
	case errors.Is(err, pveerrors.ErrUnauthorized):
		return errors.New("authentication failed, check API token and expiry")
	case errors.Is(err, pveerrors.ErrForbidden):
		return errors.New("cannot read token permissions, check Proxmox access")
	case err != nil:
		return errors.New("cannot check permissions, verify connectivity, TLS trust and API endpoint")
	}
	var grants map[string]map[string]json.RawMessage
	if json.Unmarshal(*raw, &grants) != nil || grants == nil {
		return errors.New("invalid permissions response")
	}
	fmt.Fprintln(out, "TLS and authentication OK")
	// Proxmox values indicate propagation. Even a zero grants the privilege at that path.
	var missing error
	for _, priv := range []string{"VM.Audit", "Sys.Audit", "Datastore.Audit", "VM.Allocate", "VM.PowerMgmt"} {
		found := false
		for _, acl := range grants {
			if _, ok := acl[priv]; ok {
				found = true
				break
			}
		}
		if !found {
			if priv == "VM.Audit" {
				missing = errors.New("missing VM.Audit for container visibility")
				continue
			}
			fmt.Fprintf(out, "No %s grant reported\n", priv)
		}
	}
	info, err := proxmox.Discover(ctx, client, c.Scope, "")
	if err != nil {
		return errors.Join(missing, err)
	}
	if len(info.Nodes) == 0 {
		return errors.Join(missing, errors.New("no online nodes visible, check node filters and access"))
	}
	for _, n := range info.Nodes {
		fmt.Fprintf(out, "Node %q version %q rootfs=%t templates=%t bridges=%d\n", n.Name, n.Version, n.Capabilities.RootFS, n.Capabilities.Templates, len(n.Bridges))
	}
	return missing
}

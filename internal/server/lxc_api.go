package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
)

// Keep VMIDs as JSON numbers until Int64 validates them. The generated
// client's PVEInt accepts fractions and silently discards their decimals.
func visibleContainers(ctx context.Context, t target, node string) ([]containerInfo, error) {
	policy, err := t.gate.cfg.connection(t.name)
	if err != nil {
		return nil, err
	}
	raw, err := t.client.GetBytesCtx(ctx, "/cluster/resources", map[string]any{"type": "vm"})
	if err != nil {
		return nil, errors.New("cannot list containers, check cluster access")
	}
	var response struct{ Data []json.RawMessage }
	if json.Unmarshal(raw, &response) != nil || response.Data == nil {
		return nil, errors.New("invalid cluster resource response")
	}
	var items []containerInfo
	for _, row := range response.Data {
		var kind struct{ Type string }
		if json.Unmarshal(row, &kind) != nil || kind.Type == "" {
			return nil, errors.New("invalid cluster resource type")
		}
		if kind.Type != "lxc" {
			continue
		}
		var scope struct{ Node, Pool string }
		if json.Unmarshal(row, &scope) != nil {
			return nil, errors.New("invalid resource scope")
		}
		if !policy.Nodes.allows(scope.Node) || !policy.Pools.allows(scope.Pool) || node != "" && node != scope.Node {
			continue
		}
		var r struct {
			Template                pve.PVEBool
			Name, Status, Tags      string
			VMID                    json.Number
			MaxCPU, MaxMem, MaxDisk pve.PVEInt
		}
		if json.Unmarshal(row, &r) != nil {
			return nil, errors.New("invalid container response")
		}
		id, err := r.VMID.Int64()
		if err != nil || id <= 0 || scope.Node == "" || r.Status == "" {
			return nil, errors.New("incomplete or invalid container identity or status")
		}
		items = append(items, containerInfo{
			template: r.Template.Bool(), ID: id, Name: r.Name, Node: scope.Node, Status: r.Status, Pool: scope.Pool,
			Cores: int64(r.MaxCPU), Memory: int64(r.MaxMem), Disk: int64(r.MaxDisk),
			Tags: strings.FieldsFunc(r.Tags, func(ch rune) bool { return ch == ';' || ch == ',' }),
		})
	}
	slices.SortFunc(items, func(a, b containerInfo) int { return cmp.Compare(a.ID, b.ID) })
	return items, nil
}

func (c *containerInfo) refresh(ctx context.Context, client pve.Client, renamedTo *string) error {
	path := fmt.Sprintf("/nodes/%s/lxc/%d/status/current", url.PathEscape(c.Node), c.ID)
	raw, err := client.GetBytesCtx(ctx, path, nil)
	var response struct {
		Data struct {
			UID                   string
			HA                    struct{ Managed *pve.PVEBool }
			VMID                  json.Number
			Status                string
			Name                  *string
			CPUs, MaxMem, MaxDisk *pve.PVEInt
		}
	}
	invalid := errors.New("cannot verify runtime state, refresh lxc_list")
	if err != nil || json.Unmarshal(raw, &response) != nil {
		return invalid
	}
	state := response.Data
	id, err := state.VMID.Int64()
	if err != nil || id != c.ID || state.Status == "" || state.Name != nil && c.Name != "" && *state.Name != c.Name && (renamedTo == nil || *state.Name != *renamedTo) {
		return invalid
	}
	// Cluster inventory may not have cached the name of a new guest yet.
	if state.Name != nil {
		c.Name = *state.Name
	}
	c.Status = state.Status
	c.uid = state.UID
	c.unmanaged = state.HA.Managed != nil && !state.HA.Managed.Bool()
	if state.CPUs != nil {
		c.Cores = state.CPUs.Int()
	}
	if state.MaxMem != nil {
		c.Memory = state.MaxMem.Int()
	}
	if state.MaxDisk != nil {
		c.Disk = state.MaxDisk.Int()
	}
	return nil
}

func (d *containerDetails) readSettings(ctx context.Context, client pve.Client, fields projection) error {
	id := strconv.FormatInt(d.Container.ID, 10)
	rows, err := nodes.New(client).ListLxcPending(ctx, d.Container.Node, id)
	if err != nil {
		return errors.New("cannot inspect pending configuration")
	}
	return d.settings(*rows, fields)
}

// Proxmox returns the effective value and the pending replacement together.
// Only expose known scalar settings. Raw mount and network strings can contain
// host paths and identifiers outside the caller's resource allowlists.
func (d *containerDetails) settings(rows []json.RawMessage, fields projection) error {
	current, pending := map[string]string{}, map[string]string{}
	if fields.current {
		d.Current = &current
	}
	if fields.pending {
		d.Pending = &pending
	}
	for _, row := range rows {
		var entry struct {
			Key            string
			Value, Pending any
			Delete         pve.PVEInt
		}
		if json.Unmarshal(row, &entry) != nil || entry.Key == "" {
			return errors.New("invalid container setting")
		}
		switch entry.Key {
		case "hostname", "cores", "memory", "swap", "onboot", "unprivileged", "cpulimit", "cpuunits", "arch", "ostype", "protection", "tags":
		default:
			if d.Pending != nil && (entry.Pending != nil || entry.Delete != 0) {
				d.OtherPending = true
			}
			continue
		}
		for _, value := range []any{entry.Value, entry.Pending} {
			switch value.(type) {
			case nil, string, float64, bool:
			default:
				return errors.New("expected a scalar container setting")
			}
		}
		if entry.Value != nil {
			current[entry.Key] = fmt.Sprint(entry.Value)
		}
		if entry.Delete != 0 {
			if d.Pending != nil {
				d.PendingDelete = append(d.PendingDelete, entry.Key)
			}
		} else if entry.Pending != nil {
			pending[entry.Key] = fmt.Sprint(entry.Pending)
		}
	}
	slices.Sort(d.PendingDelete)
	return nil
}

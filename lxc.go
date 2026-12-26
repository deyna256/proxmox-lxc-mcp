package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/cluster"
	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
)

type lxcArgs struct {
	clusterArgs
	Detail string   `json:"detail,omitempty" jsonschema:"compact (default) or full to include pool and tags."`
	Fields []string `json:"fields,omitempty" jsonschema:"Select cores, memory_bytes, disk_bytes, pool or tags. lxc_get also supports current and pending. Identity and status are always returned."`
}

type listArgs struct {
	lxcArgs
	Name   string `json:"name,omitempty" jsonschema:"Case-sensitive hostname glob, for example dev-*."`
	Pool   string `json:"pool,omitempty"`
	Status string `json:"status,omitempty"`
	Tag    string `json:"tag,omitempty" jsonschema:"Match one exact tag."`
	Limit  *int   `json:"limit,omitempty" jsonschema:"Page size from 1 to 200. Default 50."`
	Offset int    `json:"offset,omitempty" jsonschema:"Zero-based start position."`
}

type getArgs struct {
	lxcArgs
	ID   *int64 `json:"id,omitempty" jsonschema:"Positive VMID. Omit when specifying name."`
	Name string `json:"name,omitempty" jsonschema:"Exact hostname. Omit when specifying id."`
}

type containerInfo struct {
	ID     int64    `json:"id"`
	Name   string   `json:"name"`
	Node   string   `json:"node"`
	Status string   `json:"status"`
	Cores  int64    `json:"cores,omitempty"`
	Memory int64    `json:"memory_bytes,omitempty"`
	Disk   int64    `json:"disk_bytes,omitempty"`
	Pool   string   `json:"pool,omitempty"`
	Tags   []string `json:"tags,omitempty"`
}

type containerPage struct {
	Status     string          `json:"status"`
	Connection string          `json:"connection"`
	Items      []containerInfo `json:"items"`
	NextOffset int             `json:"next_offset,omitempty"`
}

type containerDetails struct {
	Status        string             `json:"status"`
	Connection    string             `json:"connection"`
	Container     containerInfo      `json:"container"`
	Current       *map[string]string `json:"current,omitempty"`
	Pending       *map[string]string `json:"pending,omitempty"`
	OtherPending  bool               `json:"other_pending,omitempty"`
	PendingDelete []string           `json:"pending_delete,omitempty"`
}

func (a lxcArgs) validate(get bool) error {
	if a.Detail != "" && a.Detail != "compact" && a.Detail != "full" {
		return errors.New("detail must be compact or full")
	}
	for _, field := range a.Fields {
		switch field {
		case "id", "name", "node", "status", "cores", "memory_bytes", "disk_bytes", "pool", "tags":
			continue
		case "current", "pending":
			if get {
				continue
			}
		}
		return errors.New("unsupported field for this tool")
	}
	return nil
}

func (a lxcArgs) wants(field string) bool {
	if a.Fields != nil {
		return slices.Contains(a.Fields, field)
	}
	return a.Detail == "full" || field != "pool" && field != "tags"
}

func (a lxcArgs) project(c containerInfo) containerInfo {
	if !a.wants("cores") {
		c.Cores = 0
	}
	if !a.wants("memory_bytes") {
		c.Memory = 0
	}
	if !a.wants("disk_bytes") {
		c.Disk = 0
	}
	if !a.wants("pool") {
		c.Pool = ""
	}
	if !a.wants("tags") {
		c.Tags = nil
	}
	return c
}

func visibleContainers(ctx context.Context, t target, node string) ([]containerInfo, error) {
	kind := "vm"
	rows, err := cluster.New(t.client).ListResources(ctx, &cluster.ListResourcesParams{Type: &kind})
	if err != nil {
		return nil, errors.New("cannot list containers, check cluster access")
	}
	var items []containerInfo
	for _, row := range *rows {
		var r struct {
			Type, Node, Name, Pool, Status, Tags string
			VMID, MaxCPU, MaxMem, MaxDisk        pve.PVEInt
		}
		if json.Unmarshal(row, &r) != nil {
			return nil, errors.New("invalid cluster resource response")
		}
		if r.Type != "lxc" || !t.policy.Nodes.allows(r.Node) || !t.policy.Pools.allows(r.Pool) || node != "" && node != r.Node {
			continue
		}
		if r.VMID <= 0 || r.Node == "" || r.Status == "" {
			return nil, errors.New("incomplete container identity or status")
		}
		items = append(items, containerInfo{
			ID: int64(r.VMID), Name: r.Name, Node: r.Node, Status: r.Status, Pool: r.Pool,
			Cores: int64(r.MaxCPU), Memory: int64(r.MaxMem), Disk: int64(r.MaxDisk),
			Tags: strings.FieldsFunc(r.Tags, func(ch rune) bool { return ch == ';' || ch == ',' }),
		})
	}
	slices.SortFunc(items, func(a, b containerInfo) int { return cmp.Compare(a.ID, b.ID) })
	return items, nil
}

func listLXC(ctx context.Context, t target, a listArgs) (containerPage, error) {
	if err := a.validate(false); err != nil {
		return containerPage{}, err
	}
	limit := 50
	if a.Limit != nil {
		limit = *a.Limit
	}
	if limit < 1 || limit > 200 || a.Offset < 0 {
		return containerPage{}, errors.New("limit must be 1 to 200 and offset must be non-negative")
	}
	if _, err := path.Match(a.Name, ""); err != nil {
		return containerPage{}, errors.New("invalid hostname pattern")
	}
	items, err := visibleContainers(ctx, t, a.Node)
	if err != nil {
		return containerPage{}, err
	}
	page := containerPage{Status: "completed", Connection: t.name, Items: []containerInfo{}}
	skip := a.Offset
	for _, c := range items {
		matches, _ := path.Match(a.Name, c.Name)
		if (a.Name != "" && !matches) ||
			(a.Pool != "" && a.Pool != c.Pool) ||
			(a.Status != "" && a.Status != c.Status) ||
			(a.Tag != "" && !slices.Contains(c.Tags, a.Tag)) {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		if len(page.Items) == limit {
			page.NextOffset = a.Offset + limit
			break
		}
		page.Items = append(page.Items, a.project(c))
	}
	return page, nil
}

func getLXC(ctx context.Context, t target, a getArgs) (containerDetails, error) {
	if err := a.validate(true); err != nil {
		return containerDetails{}, err
	}
	c, err := a.resolve(ctx, t)
	if err != nil {
		return containerDetails{}, err
	}
	api := nodes.New(t.client)
	id := strconv.FormatInt(c.ID, 10)
	state, err := api.ListLxcStatusCurrent(ctx, c.Node, id)
	if err != nil || int64(state.Vmid) != c.ID || state.Status == "" || state.Name != nil && *state.Name != c.Name {
		return containerDetails{}, errors.New("cannot verify runtime state, refresh lxc_list")
	}
	c.Status = state.Status
	result := containerDetails{Status: "completed", Connection: t.name, Container: a.project(c)}
	if !a.wants("current") && !a.wants("pending") {
		return result, nil
	}
	rows, err := api.ListLxcPending(ctx, c.Node, id)
	if err != nil {
		return containerDetails{}, errors.New("cannot inspect pending configuration")
	}
	if err := result.settings(*rows, a); err != nil {
		return containerDetails{}, err
	}
	return result, nil
}

func (a getArgs) resolve(ctx context.Context, t target) (containerInfo, error) {
	byID := a.ID != nil && *a.ID > 0 && a.Name == ""
	byName := a.ID == nil && validName(a.Name) && !strings.ContainsAny(a.Name, "*?[]")
	if !byID && !byName {
		return containerInfo{}, errors.New("provide exactly one positive id or exact hostname without wildcards")
	}
	items, err := visibleContainers(ctx, t, a.Node)
	if err != nil {
		return containerInfo{}, err
	}
	var matches []containerInfo
	for _, c := range items {
		if byID && c.ID == *a.ID || byName && c.Name == a.Name {
			matches = append(matches, c)
		}
	}
	if len(matches) == 0 {
		return containerInfo{}, errors.New("container unavailable, check lxc_list")
	}
	if len(matches) > 1 {
		var choices []string
		for _, c := range matches {
			choices = append(choices, fmt.Sprintf("%d on %s", c.ID, c.Node))
		}
		return containerInfo{}, errors.New("ambiguous container, select an id or node: " + strings.Join(choices, ", "))
	}
	return matches[0], nil
}

// Proxmox returns the effective value and the pending replacement together.
// Only expose known scalar settings. Raw mount and network strings can contain
// host paths and identifiers outside the caller's resource allowlists.
func (d *containerDetails) settings(rows []json.RawMessage, a getArgs) error {
	current, pending := map[string]string{}, map[string]string{}
	if a.wants("current") {
		d.Current = &current
	}
	if a.wants("pending") {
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

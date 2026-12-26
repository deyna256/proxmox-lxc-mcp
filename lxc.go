package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

type lxcArgs struct {
	clusterArgs
	Detail string   `json:"detail,omitempty" jsonschema:"compact (default) or full to include pool and tags."`
	Fields []string `json:"fields,omitempty" jsonschema:"Select container fields from the output schema instead of detail. lxc_get also supports current and pending. Identity and status are always returned."`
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
	renamedTo *string
	lxcArgs
	ID   *int64 `json:"id,omitempty" jsonschema:"Positive VMID. Omit when specifying name."`
	Name string `json:"name,omitempty" jsonschema:"Exact hostname. Omit when specifying id."`
}

type containerInfo struct {
	template  bool
	unmanaged bool
	uid       string
	ID        int64    `json:"id"`
	Name      string   `json:"name"`
	Node      string   `json:"node"`
	Status    string   `json:"status"`
	Cores     int64    `json:"cores,omitempty"`
	Memory    int64    `json:"memory_bytes,omitempty"`
	Disk      int64    `json:"disk_bytes,omitempty"`
	Pool      string   `json:"pool,omitempty"`
	Tags      []string `json:"tags,omitempty"`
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

type projection struct {
	cores, memory, disk, pool, tags bool
	current, pending                bool
}

func (a lxcArgs) projection() (projection, error) {
	if a.Detail != "" && a.Detail != "compact" && a.Detail != "full" {
		return projection{}, errors.New("detail must be compact or full")
	}
	if a.Fields == nil {
		full := a.Detail == "full"
		return projection{cores: true, memory: true, disk: true, pool: full, tags: full}, nil
	}
	var fields projection
	for _, field := range a.Fields {
		switch field {
		case "id", "name", "node", "status":
		case "cores":
			fields.cores = true
		case "memory_bytes":
			fields.memory = true
		case "disk_bytes":
			fields.disk = true
		case "pool":
			fields.pool = true
		case "tags":
			fields.tags = true
		case "current":
			fields.current = true
		case "pending":
			fields.pending = true
		default:
			return projection{}, errors.New("unsupported field for this tool")
		}
	}
	return fields, nil
}

func (fields projection) project(c containerInfo) containerInfo {
	if !fields.cores {
		c.Cores = 0
	}
	if !fields.memory {
		c.Memory = 0
	}
	if !fields.disk {
		c.Disk = 0
	}
	if !fields.pool {
		c.Pool = ""
	}
	if !fields.tags {
		c.Tags = nil
	}
	return c
}

func listLXC(ctx context.Context, t target, a listArgs) (containerPage, error) {
	fields, err := a.projection()
	if err != nil {
		return containerPage{}, err
	}
	if fields.current || fields.pending {
		return containerPage{}, errors.New("configuration fields require lxc_get")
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
		page.Items = append(page.Items, fields.project(c))
	}
	return page, nil
}

func getLXC(ctx context.Context, t target, a getArgs) (containerDetails, error) {
	fields, err := a.projection()
	if err != nil {
		return containerDetails{}, err
	}
	if a.Fields == nil {
		fields.current, fields.pending = true, true
	}
	c, err := a.resolve(ctx, t)
	if err != nil {
		return containerDetails{}, err
	}
	if err := c.refresh(ctx, t.client, a.renamedTo); err != nil {
		return containerDetails{}, err
	}
	result := containerDetails{Status: "completed", Connection: t.name, Container: fields.project(c)}
	if fields.current || fields.pending {
		if err := result.readSettings(ctx, t.client, fields); err != nil {
			return containerDetails{}, err
		}
	}
	return result, nil
}

var errContainerUnavailable = errors.New("container unavailable, check lxc_list")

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
		return containerInfo{}, errContainerUnavailable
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

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var backupActions = map[string]string{
	"list":    "list archives by storage or container",
	"create":  "back up one container to storage using snapshot mode and zstd",
	"restore": "restore an exact backup to a free vmid by default, overwrite only a stopped container",
	"delete":  "permanently delete an exact backup volume",
}

type backupArgs struct {
	existingArgs
	writeOptions
	Action    string `json:"action"`
	Storage   string `json:"storage,omitempty" jsonschema:"Archive storage for list or create. Destination disk storage for restore."`
	Backup    string `json:"backup,omitempty" jsonschema:"Exact backup volume ID from list."`
	VMID      *int64 `json:"vmid,omitempty" jsonschema:"Destination VMID for restore. Defaults to a new ID."`
	Pool      string `json:"pool,omitempty"`
	Overwrite bool   `json:"overwrite,omitempty"`
	Mode      string `json:"mode,omitempty" jsonschema:"Only snapshot is supported."`
	Compress  string `json:"compress,omitempty" jsonschema:"Only zstd is supported."`
	Limit     *int   `json:"limit,omitempty"`
	Offset    *int   `json:"offset,omitempty"`
}

type backupInfo struct {
	Backup    string `json:"backup"`
	VMID      int64  `json:"vmid"`
	Timestamp int64  `json:"timestamp"`
	Size      int64  `json:"size_bytes"`
	Protected bool   `json:"protected"`
}

type backupResult struct {
	writeResult
	Items      *[]backupInfo `json:"items,omitempty"`
	NextOffset int           `json:"next_offset,omitempty"`
	Backup     string        `json:"backup,omitempty"`
	Excluded   []string      `json:"excluded,omitempty"`
}

func (a backupArgs) validate() error {
	target := a.ID != nil || a.Name != ""
	invalid := errors.New("check backup action, target, storage and action-specific options")
	if a.Storage != "" && !storageName.MatchString(a.Storage) ||
		a.Action != "restore" && (a.VMID != nil || a.Overwrite || a.Pool != "") ||
		a.Action != "list" && (a.Limit != nil || a.Offset != nil) ||
		a.Action != "create" && (a.Mode != "" || a.Compress != "") {
		return invalid
	}
	switch a.Action {
	case "list":
		if !target && a.Storage == "" || a.Backup != "" || a.writeOptions != (writeOptions{}) || value(a.Limit, 50) < 1 || value(a.Limit, 50) > 200 || value(a.Offset, 0) < 0 {
			return invalid
		}
	case "create":
		if !target || a.Storage == "" || a.Backup != "" || a.Mode != "" && a.Mode != "snapshot" || a.Compress != "" && a.Compress != "zstd" {
			return invalid
		}
	case "restore", "delete":
		if target || backupOwner(a.Backup) == 0 {
			return invalid
		}
		if a.Action == "delete" && a.Storage != "" || a.Action == "restore" && a.Storage == "" {
			return invalid
		}
		if a.Overwrite && (a.VMID == nil || a.Pool != "") {
			return errors.New("overwrite requires an explicit vmid and preserves its pool")
		}
		if a.Pool != "" && !validName(a.Pool) {
			return invalid
		}
	default:
		return invalid
	}
	return nil
}

func backupTool(ctx context.Context, t target, req *mcp.CallToolRequest, a backupArgs) (*mcp.CallToolResult, backupResult, error) {
	if applies(t.gate.cfg.DisabledTools, "lxc_backup."+a.Action) {
		return nil, backupResult{}, errors.New("backup action disabled")
	}
	if err := a.validate(); err != nil {
		return nil, backupResult{}, err
	}
	if a.Action == "list" {
		ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		out, err := t.listBackups(ctx, a)
		return nil, out, err
	}
	op := &backupChange{target: t, args: a}
	res, w, err := t.write(ctx, req, op, a.writeOptions)
	out := backupResult{writeResult: w}
	if err == nil && w.Status != "" {
		out.Backup = op.result
		out.Excluded = op.excluded
	}
	return res, out, err
}

var archiveID = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._-]*:backup/(?:vzdump-lxc-([1-9][0-9]{2,8})-[0-9]{4}_[0-9]{2}_[0-9]{2}-[0-9]{2}_[0-9]{2}_[0-9]{2}\.tar(?:\.(?:gz|lzo|zst))?|ct/([1-9][0-9]{2,8})/[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)$`)

func backupOwner(name string) int64 {
	m := archiveID.FindStringSubmatch(name)
	if m == nil {
		return 0
	}
	id, _ := strconv.ParseInt(m[1]+m[2], 10, 64)
	return id
}

func (t target) backupNode(ctx context.Context, node, storage string) (nodeInfo, error) {
	c := t.gate.cfg.Connections[t.name]
	api := nodes.New(t.client)
	items, err := onlineNodes(ctx, api, c, node)
	if err != nil || len(items) != 1 {
		return nodeInfo{}, errors.New("select one online backup node")
	}
	n := items[0]
	if err := n.inspectStorage(ctx, api, c.Storages); err != nil {
		return nodeInfo{}, err
	}
	if len(stores(n, "backup", storage, 0)) == 0 {
		return nodeInfo{}, errors.New("no eligible backup storage")
	}
	return n, nil
}

func (t target) archives(ctx context.Context, node, store string) ([]backupInfo, error) {
	rows, err := nodes.New(t.client).ListStorageContent(ctx, node, store, &nodes.ListStorageContentParams{Content: new("backup")})
	invalid := errors.New("cannot establish backup inventory")
	if err != nil || rows == nil || *rows == nil {
		return nil, invalid
	}
	seen := map[string]bool{}
	var result []backupInfo
	for _, row := range *rows {
		var v struct {
			Volid             string
			VMID, Ctime, Size json.Number
			Protected         pve.PVEBool
		}
		if json.Unmarshal(row, &v) != nil || !strings.HasPrefix(v.Volid, store+":backup/") || seen[v.Volid] {
			return nil, invalid
		}
		seen[v.Volid] = true
		id := backupOwner(v.Volid)
		if id == 0 {
			continue
		}
		timestamp, e := v.Ctime.Int64()
		size, se := v.Size.Int64()
		if v.VMID.String() != strconv.FormatInt(id, 10) || e != nil || timestamp <= 0 || se != nil || size < 0 {
			return nil, invalid
		}
		result = append(result, backupInfo{v.Volid, id, timestamp, size, v.Protected.Bool()})
	}
	return result, nil
}

func (t target) listBackups(ctx context.Context, a backupArgs) (backupResult, error) {
	var id int64
	if a.ID != nil || a.Name != "" {
		c, err := a.resolve(ctx, t)
		if err != nil {
			return backupResult{}, err
		}
		id, a.Node = c.ID, c.Node
	}
	n, err := t.backupNode(ctx, a.Node, a.Storage)
	if err != nil {
		return backupResult{}, err
	}
	policy := t.gate.cfg.Connections[t.name]
	allowed := map[int64]bool{}
	if id == 0 && (policy.Pools != nil || policy.Nodes != nil) {
		guests, err := visibleContainers(ctx, t, "")
		if err != nil {
			return backupResult{}, err
		}
		for _, g := range guests {
			allowed[g.ID] = true
		}
	}
	items := []backupInfo{}
	for _, store := range stores(n, "backup", a.Storage, 0) {
		rows, err := t.archives(ctx, n.Name, store)
		if err != nil {
			return backupResult{}, err
		}
		for _, v := range rows {
			if id == v.VMID || id == 0 && (policy.Pools == nil && policy.Nodes == nil || allowed[v.VMID]) {
				items = append(items, v)
			}
		}
	}
	slices.SortFunc(items, func(a, b backupInfo) int {
		return cmp.Or(cmp.Compare(b.Timestamp, a.Timestamp), strings.Compare(a.Backup, b.Backup))
	})
	page := backupResult{writeResult: writeResult{Connection: t.name, Node: n.Name, ID: id, Status: "completed"}}
	offset, limit := value(a.Offset, 0), value(a.Limit, 50)
	items = items[min(offset, len(items)):]
	if len(items) > limit {
		items = items[:limit]
		page.NextOffset = offset + limit
	}
	page.Items = &items
	return page, nil
}

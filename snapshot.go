package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var snapshotActions = map[string]string{
	"list":     "list named snapshots and parents",
	"create":   "create an explicit snapshot",
	"rollback": "permanently discard changes since a snapshot on a stopped guest",
	"delete":   "permanently remove a snapshot without dependent snapshots",
}

type snapshotArgs struct {
	existingArgs
	writeOptions
	Action   string `json:"action"`
	Snapshot string `json:"snapshot,omitempty" jsonschema:"Exact snapshot name. Required for writes."`
	Limit    *int   `json:"limit,omitempty"`
	Offset   *int   `json:"offset,omitempty"`
}

type snapshotInfo struct {
	Name      string `json:"name"`
	Parent    string `json:"parent,omitempty"`
	Timestamp int64  `json:"timestamp"`
	State     string `json:"state,omitempty"`
}

type snapshotResult struct {
	writeResult
	Items      *[]snapshotInfo `json:"items,omitempty"`
	NextOffset int             `json:"next_offset,omitempty"`
}

var snapshotName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]{1,39}$`)

func snapshotTool(ctx context.Context, t target, req *mcp.CallToolRequest, a snapshotArgs) (*mcp.CallToolResult, snapshotResult, error) {
	if applies(t.gate.cfg.DisabledTools, "lxc_snapshot."+a.Action) {
		return nil, snapshotResult{}, errors.New("snapshot action disabled")
	}
	if a.Action != "list" {
		if a.Limit != nil || a.Offset != nil || !snapshotName.MatchString(a.Snapshot) || a.Snapshot == "current" || a.Snapshot == "vzdump" {
			return nil, snapshotResult{}, errors.New("supply a valid, non-reserved snapshot name without pagination")
		}
		res, out, err := t.write(ctx, req, &snapshotChange{target: t, args: a}, a.writeOptions)
		return res, snapshotResult{writeResult: out}, err
	}
	limit, offset := value(a.Limit, 50), value(a.Offset, 0)
	if a.Snapshot != "" || a.writeOptions != (writeOptions{}) || limit < 1 || limit > 200 || offset < 0 {
		return nil, snapshotResult{}, errors.New("list accepts only a target, limit 1 to 200 and non-negative offset")
	}
	ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()
	c, err := a.resolve(ctx, t)
	if err != nil {
		return nil, snapshotResult{}, err
	}
	tree, err := t.snapshots(ctx, c.Node, c.ID)
	if err != nil {
		return nil, snapshotResult{}, err
	}
	page := snapshotResult{writeResult: writeResult{Connection: t.name, Node: c.Node, ID: c.ID, Status: "completed"}}
	items := tree.items[min(offset, len(tree.items)):]
	if len(items) > limit {
		items = items[:limit]
		page.NextOffset = offset + limit
	}
	page.Items = &items
	return nil, page, nil
}

type snapshotTree struct {
	items          []snapshotInfo
	parent, digest string
	running        bool
}

func (t target) snapshots(ctx context.Context, node string, id int64) (snapshotTree, error) {
	rows, err := nodes.New(t.client).ListLxcSnapshot(ctx, node, strconv.FormatInt(id, 10))
	invalid := errors.New("cannot establish snapshot tree")
	if err != nil || rows == nil {
		return snapshotTree{}, invalid
	}
	tree := snapshotTree{items: []snapshotInfo{}}
	parents := map[string]string{}
	for _, row := range *rows {
		var s struct {
			Name, Parent, Digest, Snapstate string
			Snaptime                        int64
			Running                         *pve.PVEBool
		}
		if json.Unmarshal(row, &s) != nil || !snapshotName.MatchString(s.Name) {
			return snapshotTree{}, invalid
		}
		if _, exists := parents[s.Name]; exists {
			return snapshotTree{}, invalid
		}
		parents[s.Name] = s.Parent
		if s.Name == "current" {
			if s.Running == nil || s.Digest == "" {
				return snapshotTree{}, invalid
			}
			tree.parent, tree.running, tree.digest = s.Parent, s.Running.Bool(), s.Digest
			continue
		}
		tree.items = append(tree.items, snapshotInfo{s.Name, s.Parent, s.Snaptime, s.Snapstate})
	}
	if tree.digest == "" {
		return snapshotTree{}, invalid
	}
	checked := map[string]bool{}
	for child := range parents {
		var path []string
		for child != "" && !checked[child] {
			parent, ok := parents[child]
			if !ok || parent == "current" || len(path) >= len(parents) {
				return snapshotTree{}, invalid
			}
			path = append(path, child)
			child = parent
		}
		for _, name := range path {
			checked[name] = true
		}
	}
	slices.SortFunc(tree.items, func(a, b snapshotInfo) int { return strings.Compare(a.Name, b.Name) })
	return tree, nil
}

type snapshotChange struct {
	target
	args     snapshotArgs
	before   snapshotTree
	saved    guestConfig
	retained map[string]bool
}

func (op *snapshotChange) Plan(ctx context.Context) (changePlan, error) {
	state, err := op.inspectGuest(ctx, op.args.existingArgs)
	if err != nil {
		return changePlan{}, err
	}
	p := state.changePlan
	tree, err := op.snapshots(ctx, p.Node, p.VMID)
	if err != nil || tree.digest != p.Digest {
		return changePlan{}, errors.New("refresh the guest and snapshot inventory")
	}
	op.before = tree
	name, action := op.args.Snapshot, op.args.Action
	var found snapshotInfo
	for _, item := range tree.items {
		if item.State != "" {
			return changePlan{}, errors.New("resolve incomplete snapshots before writing")
		}
		if item.Name == name {
			found = item
		}
		if item.Parent == name {
			return changePlan{}, errors.New("dependent snapshots exist")
		}
	}
	if action == "create" && found.Name != "" || action != "create" && found.Name == "" {
		return changePlan{}, errors.New("check snapshot name using list")
	}
	api := nodes.New(op.client)
	feature, err := api.ListLxcFeature(ctx, p.Node, strconv.FormatInt(p.VMID, 10), &nodes.ListLxcFeatureParams{Feature: "snapshot"})
	if err != nil || !feature.HasFeature.Bool() {
		return changePlan{}, errors.New("snapshot support unavailable for this storage")
	}
	effect := "create snapshot " + name
	if action != "create" {
		if found.Timestamp <= 0 {
			return changePlan{}, errors.New("unknown snapshot timestamp")
		}
		saved, err := op.snapshotConfig(ctx, p, found)
		if err != nil {
			return changePlan{}, err
		}
		p.includeConfig(saved)
		op.saved = saved
		effect = fmt.Sprintf("permanently delete snapshot %s (timestamp %d)", name, found.Timestamp)
		if action == "rollback" {
			c := state.guest
			if err := c.refresh(ctx, op.client, nil); err != nil {
				return changePlan{}, err
			}
			if !c.unmanaged || c.Name == "" || c.Name != state.current.Hostname {
				return changePlan{}, errors.New("rollback requires an identified container outside HA management")
			}
			p.UID, p.Previous = c.uid, c.Status
			if tree.running || c.Status != "stopped" {
				return changePlan{}, errors.New("stop the guest before rollback")
			}
			if err := op.planRollback(ctx, &p, state.current); err != nil {
				return changePlan{}, err
			}
			effect = fmt.Sprintf("roll back to %s (timestamp %d), permanently discard later disk and configuration changes and leave the guest stopped", name, found.Timestamp)
		}
	}
	p.Steps = []step{{"lxc_snapshot." + action, effect}}
	return p, nil
}

func (op *snapshotChange) snapshotConfig(ctx context.Context, p changePlan, item snapshotInfo) (guestConfig, error) {
	path := fmt.Sprintf("/nodes/%s/lxc/%d/snapshot/%s/config", url.PathEscape(p.Node), p.VMID, item.Name)
	raw, err := op.client.GetBytesCtx(ctx, path, nil)
	invalid := errors.New("cannot verify snapshot configuration and storage")
	if err != nil {
		return guestConfig{}, invalid
	}
	cfg, fields, err := decodeConfig(raw, false)
	var timestamp int64
	if err != nil || json.Unmarshal(fields["snaptime"], &timestamp) != nil || timestamp != item.Timestamp || cfg.Template.Bool() {
		return guestConfig{}, invalid
	}
	cfg, err = cfg.withVolumes(fields)
	if err != nil {
		return guestConfig{}, err
	}
	node := nodeInfo{Name: p.Node}
	if err := node.inspectStorage(ctx, nodes.New(op.client), op.gate.cfg.Connections[op.name].Storages); err != nil {
		return guestConfig{}, err
	}
	for _, v := range cfg.Volumes {
		if len(stores(node, "rootdir", v.Store, 0)) == 0 {
			return guestConfig{}, invalid
		}
	}
	return cfg, nil
}

func (op *snapshotChange) planRollback(ctx context.Context, p *changePlan, current guestConfig) error {
	cores, err := op.nodeCores(ctx, p.Node, op.saved.Cores == 0)
	if err != nil {
		return err
	}
	p.After = op.saved.allocation(cores)
	// PVE ignores historical unused entries and retains current disks
	// that aren't attached by the restored configuration.
	limited := op.gate.cfg.Connections[op.name].Limits.Disk > 0
	if limited {
		if err := op.sizeUnused(ctx, p.Node, p.VMID, current.Unused); err != nil {
			return err
		}
	}
	restored := op.saved.attached()
	op.retained = map[string]bool{}
	for _, v := range current.disks() {
		if !slices.ContainsFunc(restored, func(s volume) bool { return s.ID == v.ID }) {
			op.retained[v.ID] = true
			if limited {
				p.After.Disks = append(p.After.Disks, v.gib())
			}
		}
	}
	return nil
}

func (op *snapshotChange) ApplyStep(ctx context.Context, p changePlan, _ int) (string, error) {
	api := nodes.New(op.client)
	id, name := strconv.FormatInt(p.VMID, 10), op.args.Snapshot
	var kind string
	var raw *json.RawMessage
	var err error
	switch op.args.Action {
	case "create":
		kind = "vzsnapshot"
		raw, err = api.CreateLxcSnapshot(ctx, p.Node, id, &nodes.CreateLxcSnapshotParams{Snapname: name})
	case "rollback":
		kind = "vzrollback"
		raw, err = api.CreateLxcSnapshotRollback(ctx, p.Node, id, name, nil)
	case "delete":
		kind = "vzdelsnapshot"
		raw, err = api.DeleteLxcSnapshot(ctx, p.Node, id, name, nil)
	default:
		return "", errors.New("unknown snapshot action")
	}
	return op.taskResponse(p.Node, kind, id, raw, err)
}

func (op *snapshotChange) VerifyStep(ctx context.Context, p changePlan, _ int, out *writeResult) error {
	a := existingArgs{ID: &p.VMID}
	a.Node = p.Node
	c, err := a.resolve(ctx, op.target)
	if err != nil || c.Pool != p.Pool || c.template {
		return errors.New("cannot verify guest")
	}
	tree, err := op.snapshots(ctx, p.Node, p.VMID)
	if err != nil {
		return err
	}
	name := op.args.Snapshot
	index := func(item snapshotInfo) bool { return item.Name == name }
	switch op.args.Action {
	case "create":
		i := slices.IndexFunc(tree.items, index)
		if i >= 0 && tree.parent == name {
			item := tree.items[i]
			if item.Parent == op.before.parent && item.State == "" && item.Timestamp > 0 && slices.Equal(slices.Delete(tree.items, i, i+1), op.before.items) {
				return nil
			}
		}
	case "delete":
		i := slices.IndexFunc(op.before.items, index)
		parent := op.before.parent
		if parent == name {
			parent = op.before.items[i].Parent
		}
		if tree.parent == parent && slices.Equal(tree.items, slices.Delete(slices.Clone(op.before.items), i, i+1)) {
			return nil
		}
	case "rollback":
		if !tree.running && tree.parent == name && slices.Equal(tree.items, op.before.items) {
			actual, err := op.guestConfig(ctx, p.Node, p.VMID)
			if err == nil && actual.Digest == tree.digest && op.restored(actual) {
				return nil
			}
		}
	}
	return errors.New("snapshot outcome not verified")
}

func (cfg guestConfig) attached() []volume {
	return cfg.disks()[:len(cfg.Volumes)]
}

func (op *snapshotChange) restored(actual guestConfig) bool {
	saved := op.saved
	if len(actual.Unused) != len(op.retained) {
		return false
	}
	for _, v := range actual.Unused {
		if !op.retained[v.ID] {
			return false
		}
	}
	return !actual.Template.Bool() && actual.Hostname == saved.Hostname &&
		actual.Cores == saved.Cores && actual.Memory == saved.Memory && actual.Swap == saved.Swap &&
		actual.Unprivileged == saved.Unprivileged && actual.Onboot == saved.Onboot &&
		actual.Protection == saved.Protection && actual.Tags == saved.Tags &&
		slices.Equal(actual.attached(), saved.attached()) &&
		maps.EqualFunc(actual.networks, saved.networks, maps.Equal[netFields, netFields])
}

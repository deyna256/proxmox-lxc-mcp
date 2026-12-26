package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type migrateArgs struct {
	existingArgs
	writeOptions
	TargetNode    string `json:"target_node" jsonschema:"Exact destination node in the same cluster."`
	TargetStorage string `json:"target_storage,omitempty" jsonschema:"One destination storage or comma-separated source:destination pairs for local disks. Omit to keep storage names."`
	Restart       bool   `json:"restart,omitempty" jsonschema:"Allow downtime to stop and restart a running container."`
}

func migrateTool(ctx context.Context, t target, req *mcp.CallToolRequest, a migrateArgs) (*mcp.CallToolResult, writeResult, error) {
	return t.write(ctx, req, &migration{target: t, args: a}, a.writeOptions)
}

type migrationStore struct {
	to     string
	shared bool
}

type migration struct {
	target
	args          migrateArgs
	mapping       map[string]migrationStore
	current, next guestConfig
}

func (op *migration) Plan(ctx context.Context) (changePlan, error) {
	a := op.args
	c := op.gate.cfg.Connections[op.name]
	if a.TargetNode == "" || !c.Nodes.allows(a.TargetNode) {
		return changePlan{}, errors.New("select an allowed target node")
	}
	state, err := op.inspectGuest(ctx, a.existingArgs)
	if err != nil {
		return changePlan{}, err
	}
	guest, p := state.guest, state.changePlan
	if p.Node == a.TargetNode {
		return changePlan{}, errors.New("select a different node in the same cluster")
	}
	if err := guest.refresh(ctx, op.client, nil); err != nil {
		return changePlan{}, err
	}
	if guest.Name == "" || guest.Name != state.current.Hostname || !guest.unmanaged {
		return changePlan{}, errors.New("migration requires an identified guest outside HA management")
	}
	running := guest.Status == "running"
	if !running && guest.Status != "stopped" || running && !a.Restart {
		return changePlan{}, errors.New("stop the guest first or allow downtime with restart=true for a running guest")
	}
	p.UID, p.Previous, p.Destination = guest.uid, guest.Status, a.TargetNode
	api := nodes.New(op.client)
	ns, err := onlineNodes(ctx, api, c, "")
	if err != nil {
		return changePlan{}, err
	}
	source, dest := nodeInfo{}, nodeInfo{}
	for _, n := range ns {
		switch n.Name {
		case p.Node:
			source = n
		case p.Destination:
			dest = n
		}
	}
	if source.Name == "" || dest.Name == "" {
		return changePlan{}, errors.New("both nodes must be online in this cluster")
	}
	allowed, err := api.ListLxcMigrate(ctx, p.Node, strconv.FormatInt(p.VMID, 10), &nodes.ListLxcMigrateParams{Target: &p.Destination})
	if err != nil || !slices.Contains(allowed.AllowedNodes, p.Destination) || allowed.Running.Bool() != running || len(allowed.DependentHaResources) > 0 {
		return changePlan{}, errors.New("Proxmox did not confirm the requested migration")
	}
	if state.next.Cores == 0 {
		p.After.Cores = dest.Cores
	}
	if !running {
		current := state.current.allocation(dest.Cores)
		if !dest.fits(current.Cores, current.Memory) || c.Limits.Cores > 0 && current.Cores > c.Limits.Cores || c.Limits.Memory > 0 && current.Memory > c.Limits.Memory {
			return changePlan{}, errors.New("effective settings exceed destination capacity or limits")
		}
	}
	if !dest.fits(p.After.Cores, p.After.Memory) {
		return changePlan{}, errors.New("insufficient destination CPU or memory")
	}
	if len(p.Bridges) > 0 {
		if err := dest.inspectBridges(ctx, api, c.Bridges); err != nil {
			return changePlan{}, err
		}
		for _, bridge := range p.Bridges {
			if !slices.Contains(dest.Bridges, bridge) {
				return changePlan{}, errors.New("guest bridge unavailable on destination")
			}
		}
	}
	for _, n := range []*nodeInfo{&source, &dest} {
		if err := n.inspectStorage(ctx, api, c.Storages); err != nil {
			return changePlan{}, err
		}
	}
	op.current, op.next = state.current, state.next
	mapping, err := op.planStorage(ctx, &p, source, dest)
	if err != nil {
		return changePlan{}, err
	}
	op.mapping = mapping
	effect := fmt.Sprintf("migrate %q from %s to %s", guest.Name, p.Node, p.Destination)
	for _, store := range slices.Sorted(maps.Keys(mapping)) {
		p.Storages = append(p.Storages, store, mapping[store].to)
		if mapping[store].shared {
			effect += ", retain shared storage " + store
		} else {
			effect += fmt.Sprintf(", storage %s to %s", store, mapping[store].to)
		}
	}
	if running {
		effect += ", downtime while the guest stops, moves and restarts with pending changes"
	} else {
		effect += ", leave stopped"
	}
	p.Steps = []step{{"lxc_migrate", effect}}
	return p, nil
}

func parseStorageMap(spec string) (map[string]string, error) {
	m := map[string]string{}
	if spec == "" || spec == "1" {
		return m, nil
	}
	if storageName.MatchString(spec) {
		m[""] = spec
		return m, nil
	}
	for entry := range strings.SplitSeq(spec, ",") {
		from, to, _ := strings.Cut(entry, ":")
		if !storageName.MatchString(from) || !storageName.MatchString(to) || m[from] != "" {
			return nil, errors.New("use a storage ID or unique source:destination pairs")
		}
		m[from] = to
	}
	return m, nil
}

func rootStorage(n nodeInfo, name string) (storageInfo, error) {
	for _, s := range n.Storages {
		if s.Name == name && slices.Contains(s.Content, "rootdir") {
			return s, nil
		}
	}
	return storageInfo{}, errors.New("guest storage unavailable or incompatible")
}

func (op *migration) migrationVolumes(ctx context.Context, p changePlan, source nodeInfo) (map[string]volume, map[string]bool, error) {
	tree, err := op.snapshots(ctx, p.Node, p.VMID)
	if err != nil || tree.digest != p.Digest || tree.running != (p.Previous == "running") {
		return nil, nil, errors.New("cannot establish current snapshots")
	}
	// Count a volume once across effective, pending and historical settings.
	volumes := map[string]volume{}
	historical := map[string]bool{}
	add := func(v volume) {
		if v.Bytes > volumes[v.ID].Bytes {
			volumes[v.ID] = v
		}
	}
	for _, snap := range tree.items {
		if snap.State != "" || snap.Timestamp <= 0 {
			return nil, nil, errors.New("incomplete snapshot")
		}
		cfg, err := op.snapshotConfig(ctx, p, snap, source)
		if err != nil {
			return nil, nil, err
		}
		for _, v := range cfg.attached() {
			add(v)
			historical[v.Store] = true
		}
	}
	for _, cfg := range []guestConfig{op.current, op.next} {
		if len(cfg.Unused) > 0 && cfg.Unused[0].Bytes == 0 {
			if err := op.sizeUnused(ctx, p.Node, p.VMID, cfg.Unused); err != nil {
				return nil, nil, err
			}
		}
		for _, v := range cfg.disks() {
			add(v)
		}
	}
	return volumes, historical, nil
}

func (op *migration) planStorage(ctx context.Context, p *changePlan, source, dest nodeInfo) (map[string]migrationStore, error) {
	requested, err := parseStorageMap(op.args.TargetStorage)
	if err != nil {
		return nil, err
	}
	volumes, historical, err := op.migrationVolumes(ctx, *p, source)
	if err != nil {
		return nil, err
	}
	mapping := map[string]migrationStore{}
	local := map[string]map[string]storedVolume{}
	p.After.Disks = nil
	required := map[string]int64{}
	for _, id := range slices.Sorted(maps.Keys(volumes)) {
		v := volumes[id]
		p.After.Disks = append(p.After.Disks, v.gib())
		src, err := rootStorage(source, v.Store)
		if err != nil {
			return nil, err
		}
		to := src.Name
		if src.Shared {
			if requested[src.Name] != "" {
				return nil, errors.New("shared storage cannot be remapped")
			}
		} else {
			switch src.Type {
			case "dir", "lvm", "lvmthin", "zfspool", "btrfs":
			default:
				return nil, errors.New("unsupported local source storage")
			}
			if local[src.Name] == nil {
				local[src.Name], err = op.storageVolumes(ctx, p.Node, p.VMID, src.Name)
				if err != nil {
					return nil, err
				}
			}
			disk := local[src.Name][v.ID]
			if disk.linked || disk.bytes != v.Bytes {
				return nil, errors.New("cannot establish an independent local volume of the expected size")
			}
			to = cmp.Or(requested[src.Name], requested[""], src.Name)
			if v.Bytes <= 0 || v.Bytes > 1<<62-required[to] {
				return nil, errors.New("invalid aggregate disk size")
			}
			required[to] += v.Bytes
			if historical[src.Name] && src.Type != "zfspool" && src.Type != "btrfs" {
				return nil, errors.New("local snapshot cannot be migrated")
			}
		}
		dst, err := rootStorage(dest, to)
		if err != nil {
			return nil, err
		}
		if src.Shared && !dst.Shared || (src.Shared || historical[src.Name]) && src.Type != dst.Type || dst.Available < required[to] {
			return nil, errors.New("incompatible destination storage or insufficient space")
		}
		mapping[src.Name] = migrationStore{to: to, shared: src.Shared}
	}
	if requested[""] != "" && len(local) == 0 {
		return nil, errors.New("no local storage to remap")
	}
	for from := range requested {
		if from != "" && mapping[from].to == "" {
			return nil, errors.New("unknown migration source storage")
		}
	}
	return mapping, nil
}

func (op *migration) ApplyStep(ctx context.Context, p changePlan, _ int) (string, error) {
	params := nodes.CreateLxcMigrateParams{Target: p.Destination}
	if p.Previous == "running" {
		params.Restart = new(true)
	}
	var pairs []string
	for _, from := range slices.Sorted(maps.Keys(op.mapping)) {
		if to := op.mapping[from].to; to != from {
			pairs = append(pairs, from+":"+to)
		}
	}
	if len(pairs) > 0 {
		params.TargetStorage = new(strings.Join(pairs, ","))
	}
	id := strconv.FormatInt(p.VMID, 10)
	raw, err := nodes.New(op.client).CreateLxcMigrate(ctx, p.Node, id, &params)
	return op.taskResponse(p.Node, "vzmigrate", id, raw, err)
}

func (op *migration) VerifyStep(ctx context.Context, p changePlan, _ int, out *writeResult) error {
	invalid := errors.New("cannot verify migration")
	c, err := (existingArgs{ID: &p.VMID}).resolve(ctx, op.target)
	if err == nil && c.Node == p.Node && c.Pool == p.Pool && !c.template {
		out.ObservedNode, out.Power = c.Node, c.Status
		return errAwaitInventory
	}
	if err != nil || c.template || c.Pool != p.Pool || c.refresh(ctx, op.client, nil) != nil || p.UID != "" && c.uid != p.UID {
		return invalid
	}
	out.ObservedNode, out.Power = c.Node, c.Status
	expected := op.current
	if p.Previous == "running" {
		expected = op.next
	}
	if c.Node != p.Destination || c.Status != p.Previous || c.Name != expected.Hostname {
		return invalid
	}
	actual, err := op.guestConfig(ctx, c.Node, c.ID)
	if err != nil || !op.matches(ctx, p, actual, expected) {
		return invalid
	}
	next, err := op.readConfig(ctx, c.Node, c.ID, false)
	if err != nil || next.Digest != actual.Digest || !op.matches(ctx, p, next, op.next) {
		return invalid
	}
	return nil
}

func (op *migration) matches(ctx context.Context, p changePlan, actual, want guestConfig) bool {
	if err := op.sizeUnused(ctx, p.Destination, p.VMID, actual.Unused); err != nil {
		return false
	}
	if !actual.sameSettings(want) {
		return false
	}
	return slices.EqualFunc(actual.disks(), want.disks(), func(got, old volume) bool {
		store := op.mapping[old.Store]
		return got.Key == old.Key && got.Store == store.to && (!store.shared || got.ID == old.ID) && got.Mount == old.Mount && got.Bytes == old.Bytes
	})
}

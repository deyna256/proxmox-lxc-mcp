package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
)

type backupChange struct {
	target
	args     backupArgs
	before   []backupInfo
	saved    guestConfig
	excluded []string
	result   string
}

func (cfg guestConfig) excludedVolumes() []string {
	var excluded []string
	for _, v := range cfg.Volumes {
		if v.Key != "rootfs" && !v.backup {
			excluded = append(excluded, v.Key)
		}
	}
	for _, v := range cfg.Unused {
		excluded = append(excluded, v.Key)
	}
	return excluded
}

func (op *backupChange) planCreate(ctx context.Context) (changePlan, error) {
	a := op.args
	state, err := op.inspectGuest(ctx, a.existingArgs)
	if err != nil {
		return changePlan{}, err
	}
	p := state.changePlan
	if err := state.guest.refresh(ctx, op.client, nil); err != nil {
		return changePlan{}, err
	}
	p.UID, p.Previous = state.guest.uid, state.guest.Status
	n, err := op.storageNode(ctx, p.Node, a.Storage, "backup")
	if err != nil {
		return changePlan{}, err
	}
	if state.guest.Status != "stopped" {
		feature, err := nodes.New(op.client).ListLxcFeature(ctx, p.Node, strconv.FormatInt(p.VMID, 10), &nodes.ListLxcFeatureParams{Feature: "snapshot"})
		if err != nil || !feature.HasFeature.Bool() {
			return changePlan{}, errors.New("snapshot backup unavailable, stop the container first")
		}
	}
	op.before, err = op.archives(ctx, n.Name, a.Storage)
	if err != nil {
		return changePlan{}, err
	}
	op.excluded = state.current.excludedVolumes()
	effect := "back up to " + a.Storage + " using snapshot mode and zstd, keep existing backups"
	if len(op.excluded) > 0 {
		effect += ", excluded: " + strings.Join(op.excluded, ", ")
	}
	p.Storages = append(p.Storages, a.Storage)
	p.Steps = []step{{"lxc_backup.create", effect}}
	return p, nil
}

func (op *backupChange) Plan(ctx context.Context) (changePlan, error) {
	a := op.args
	if a.Action == "create" {
		return op.planCreate(ctx)
	}
	store, _, _ := strings.Cut(a.Backup, ":")
	n, err := op.storageNode(ctx, a.Node, store, "backup")
	if err != nil {
		return changePlan{}, err
	}
	rows, err := op.archives(ctx, n.Name, store)
	if err != nil {
		return changePlan{}, err
	}
	i := slices.IndexFunc(rows, func(v backupInfo) bool { return v.Backup == a.Backup })
	if i < 0 {
		return changePlan{}, errors.New("select an exact LXC backup from list")
	}
	item := rows[i]
	policy := op.gate.cfg.Connections[op.name]
	var pool string
	if policy.Pools != nil || policy.Nodes != nil {
		source, err := (existingArgs{ID: &item.VMID}).resolve(ctx, op.target)
		if err != nil {
			return changePlan{}, errors.New("select an exact LXC backup from list")
		}
		pool = source.Pool
	}
	p := changePlan{Node: n.Name, VMID: item.VMID, Pool: pool, Storages: []string{store}, Digest: fmt.Sprintf("%d:%d", item.Timestamp, item.Size)}
	if a.Action == "delete" {
		if item.Protected {
			return changePlan{}, errors.New("backup is protected")
		}
		op.before = rows
		p.Steps = []step{{"lxc_backup.delete", "permanently delete " + a.Backup}}
		return p, nil
	}
	return op.planRestore(ctx, n, p)
}

func (op *backupChange) planRestore(ctx context.Context, n nodeInfo, p changePlan) (changePlan, error) {
	a := op.args
	policy := op.gate.cfg.Connections[op.name]
	var err error
	p.Pool = a.Pool
	if a.Overwrite {
		state, err := op.inspectGuest(ctx, existingArgs{clusterArgs: clusterArgs{Node: n.Name}, ID: a.VMID})
		if err != nil {
			return changePlan{}, err
		}
		c, err := state.standalone(ctx, op.client)
		if state.protected() || err != nil || c.Status != "stopped" {
			return changePlan{}, errors.New("overwrite requires an unprotected stopped container outside HA management")
		}
		p.VMID, p.Pool, p.UID, p.Previous, p.Overwrite = c.ID, c.Pool, c.uid, c.Status, true
		p.Before = state.Before
		p.Digest += ":" + state.Digest
		p.Bridges = state.Bridges
		p.Storages = append(p.Storages, state.Storages...)
	} else {
		p.VMID, err = op.freeID(ctx, a.VMID)
		if err != nil {
			return changePlan{}, err
		}
	}
	if slices.Contains(policy.Protected, p.VMID) || !policy.Pools.allows(p.Pool) || !policy.Storages.allows(a.Storage) {
		return changePlan{}, errors.New("restore destination outside allowed scope")
	}
	api := nodes.New(op.client)
	if !a.Overwrite && p.Pool != "" {
		pools, err := visiblePools(ctx, op.client, policy.Pools)
		if err != nil || !slices.Contains(pools, p.Pool) {
			return changePlan{}, errors.New("select an eligible pool using cluster_info")
		}
	}
	raw, err := api.ListVzdumpExtractconfig(ctx, n.Name, &nodes.ListVzdumpExtractconfigParams{Volume: a.Backup})
	if err != nil || raw == nil {
		return changePlan{}, errors.New("cannot inspect archive configuration")
	}
	saved, err := archiveConfig(*raw)
	if err != nil {
		return changePlan{}, err
	}
	if uid := property(saved.Meta, "uid"); p.UID != "" && uid != "" && p.UID != uid {
		return changePlan{}, errors.New("archive and destination identities differ, restore to a free VMID")
	}
	op.saved = saved
	p.Digest += fmt.Sprintf(":%x", sha256.Sum256(*raw))
	p.After = saved.allocation(n.Cores)
	if !n.fits(p.After.Cores, p.After.Memory) {
		return changePlan{}, errors.New("insufficient destination capacity")
	}
	var required int64
	for _, v := range saved.Volumes {
		if v.Bytes > 1<<62-required {
			return changePlan{}, errors.New("invalid aggregate disk size")
		}
		required += v.Bytes
	}
	if len(stores(n, "rootdir", a.Storage, required)) == 0 {
		return changePlan{}, errors.New("select destination storage with sufficient space")
	}
	if len(saved.Bridges) > 0 {
		if err := n.inspectBridges(ctx, api, policy.Bridges); err != nil {
			return changePlan{}, err
		}
		for _, b := range saved.Bridges {
			if !slices.Contains(n.Bridges, b) {
				return changePlan{}, errors.New("restore bridge unavailable")
			}
		}
	}
	p.Storages = append(p.Storages, a.Storage)
	p.Bridges = append(p.Bridges, saved.Bridges...)
	privilege := "unprivileged"
	if p.After.Privileged {
		privilege = "privileged"
	}
	effect := fmt.Sprintf("restore %s to %s as %s, leave stopped, onboot=%t", a.Backup, a.Storage, privilege, saved.Onboot.Bool())
	if p.Pool != "" {
		effect += fmt.Sprintf(", pool %q", p.Pool)
	}
	if len(saved.networks) > 0 {
		effect += ", restore network settings with new MAC addresses, check static IPs before starting"
	}
	if p.Overwrite {
		effect = "permanently replace the stopped container and its disks, retain its UID, " + effect
	}
	op.excluded = saved.excludedVolumes()
	if len(op.excluded) > 0 {
		effect += ", no archived data for " + strings.Join(op.excluded, ", ")
	}
	p.Steps = []step{{"lxc_backup.restore", effect}}
	return p, nil
}

// extractconfig returns pct.conf text. Normalize scalar types before using
// the same volume and network checks as the live JSON configuration.
func archiveConfig(raw json.RawMessage) (guestConfig, error) {
	var text string
	invalid := errors.New("unsupported backup configuration")
	if json.Unmarshal(raw, &text) != nil {
		return guestConfig{}, invalid
	}
	fields := map[string]any{}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, v, ok := strings.Cut(line, ":")
		if !ok || key != strings.TrimSpace(key) || strings.HasPrefix(key, "lxc.") || key == "hookscript" || strings.HasPrefix(line, "[") {
			return guestConfig{}, invalid
		}
		if _, exists := fields[key]; exists {
			return guestConfig{}, invalid
		}
		v = strings.TrimSpace(v)
		switch key {
		case "cores", "memory", "swap", "unprivileged", "template", "onboot", "protection":
			num, err := strconv.Atoi(v)
			if err != nil || num < 0 {
				return guestConfig{}, invalid
			}
			fields[key] = num
		default:
			fields[key] = v
		}
	}
	data, err := json.Marshal(map[string]any{"data": fields})
	if err != nil {
		return guestConfig{}, invalid
	}
	cfg, values, err := decodeConfig(data, false)
	if err != nil || cfg.Template.Bool() || !validHostname(cfg.Hostname) || cfg.Memory <= 0 {
		return guestConfig{}, invalid
	}
	return cfg.withVolumes(values)
}

func (op *backupChange) ApplyStep(ctx context.Context, p changePlan, _ int) (string, error) {
	api := nodes.New(op.client)
	id := strconv.FormatInt(p.VMID, 10)
	a := op.args
	switch a.Action {
	case "create":
		raw, err := api.CreateVzdump(ctx, p.Node, &nodes.CreateVzdumpParams{Vmid: &id, Storage: &a.Storage, Mode: new("snapshot"), Compress: new("zstd"), Remove: new(false)})
		return op.taskResponse(p.Node, "vzdump", id, raw, err)
	case "restore":
		params := nodes.CreateLxcParams{Vmid: p.VMID, Ostemplate: a.Backup, Restore: new(true), Storage: &a.Storage, Unique: new(true), Unprivileged: new(!p.After.Privileged)}
		if p.Overwrite {
			params.Force = new(true)
		} else if p.Pool != "" {
			params.Pool = &p.Pool
		}
		raw, err := api.CreateLxc(ctx, p.Node, &params)
		return op.taskResponse(p.Node, "vzrestore", id, raw, err)
	case "delete":
		store, _, _ := strings.Cut(a.Backup, ":")
		raw, err := api.DeleteStorageContent(ctx, p.Node, store, a.Backup, nil)
		return op.taskResponse(p.Node, "imgdel", id+"@"+store, raw, err)
	default:
		return "", errors.New("unknown backup action")
	}
}

func (op *backupChange) VerifyStep(ctx context.Context, p changePlan, _ int, out *writeResult) error {
	a := op.args
	if a.Action == "restore" {
		return op.verifyRestore(ctx, p, out)
	}
	store := a.Storage
	if a.Action == "delete" {
		store, _, _ = strings.Cut(a.Backup, ":")
	}
	rows, err := op.archives(ctx, p.Node, store)
	if err != nil {
		return err
	}
	ids := map[string]bool{}
	for _, v := range op.before {
		if v.VMID == p.VMID && v.Backup != a.Backup {
			ids[v.Backup] = true
		}
	}
	var added []string
	for _, v := range rows {
		if v.VMID != p.VMID {
			continue
		}
		if ids[v.Backup] {
			delete(ids, v.Backup)
		} else {
			if v.Size == 0 {
				return errors.New("empty archive")
			}
			added = append(added, v.Backup)
		}
	}
	if a.Action == "delete" {
		if len(ids) != 0 || len(added) != 0 {
			return errors.New("unexpected archive inventory after deletion")
		}
		out.Removed = true
		op.result = a.Backup
		return nil
	}
	if len(ids) != 0 || len(added) != 1 {
		return errors.New("cannot identify one new backup")
	}
	op.result = added[0]
	return nil
}

func (op *backupChange) verifyRestore(ctx context.Context, p changePlan, out *writeResult) error {
	invalid := errors.New("cannot verify restored guest")
	c, err := (existingArgs{clusterArgs: clusterArgs{Node: p.Node}, ID: &p.VMID}).resolve(ctx, op.target)
	if !p.Overwrite && (errors.Is(err, errContainerUnavailable) ||
		err == nil && !c.template && c.Name == op.saved.Hostname && c.Pool == "" && p.Pool != "") {
		return errAwaitInventory
	}
	if err != nil || c.template || c.Pool != p.Pool || c.refresh(ctx, op.client, nil) != nil || c.Name != op.saved.Hostname || c.Status != "stopped" || p.UID != "" && c.uid != p.UID || !p.Overwrite && c.uid != "" && c.uid == property(op.saved.Meta, "uid") {
		return invalid
	}
	var digest string
	for _, current := range []bool{true, false} {
		cfg, err := op.readConfig(ctx, p.Node, p.VMID, current)
		if err != nil || digest != "" && digest != cfg.Digest || !op.matchesArchive(cfg) {
			return invalid
		}
		digest = cfg.Digest
	}
	out.Power = c.Status
	op.result = op.args.Backup
	return nil
}

func (op *backupChange) matchesArchive(cfg guestConfig) bool {
	s := op.saved
	if cfg.Template.Bool() || cfg.Hostname != s.Hostname || cfg.Unprivileged != s.Unprivileged ||
		cfg.Memory != s.Memory || cfg.Cores != s.Cores || cfg.Swap != s.Swap || cfg.Onboot != s.Onboot ||
		len(cfg.Unused) != 0 || len(cfg.Volumes) != len(s.Volumes) || len(cfg.networks) != len(s.networks) {
		return false
	}
	for slot, old := range s.networks {
		if !old.regenerated(cfg.networks[slot]) {
			return false
		}
	}
	for i, v := range cfg.Volumes {
		old := s.Volumes[i]
		if v.Store != op.args.Storage || !v.sameMount(old) || v.Bytes != old.Bytes {
			return false
		}
	}
	return true
}

package server

import (
	"context"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var diskActions = map[string]string{
	"list":   "show attached and unused volumes",
	"add":    "create a managed mount with storage, mount_path and size",
	"resize": "grow disk to an absolute size",
	"move":   "copy disk to target_storage and retain the original",
	"detach": "keep an mpN disk as an unused volume",
	"delete": "destroy unusedN with its exact volume_id",
}

type diskArgs struct {
	VolumeID string `json:"volume_id,omitempty" jsonschema:"Required for delete. Copy the exact ID returned by list."`
	existingArgs
	writeOptions
	Action      string `json:"action"`
	Disk        string `json:"disk,omitempty" jsonschema:"rootfs, mpN or unusedN from list"`
	Size        *int   `json:"size,omitempty" jsonschema:"Absolute size in GiB"`
	Mount       string `json:"mount_path,omitempty" jsonschema:"Absolute path inside the guest"`
	Storage     string `json:"storage,omitempty"`
	Destination string `json:"target_storage,omitempty"`
}

func (a diskArgs) valid() bool {
	if (a.Action == "delete") != (a.VolumeID != "") {
		return false
	}
	if a.Size != nil && (*a.Size <= 0 || *a.Size > 1<<32) {
		return false
	}
	if a.Action == "add" {
		return a.Size != nil && a.Disk == "" && a.Destination == "" && storageName.MatchString(a.Storage) && validMount(a.Mount)
	}
	if a.Storage != "" || a.Mount != "" {
		return false
	}
	switch a.Action {
	case "list":
		return a.Disk == "" && a.Size == nil && a.Destination == "" && a.writeOptions == (writeOptions{})
	case "resize":
		return a.Disk != "" && a.Size != nil && a.Destination == ""
	case "move":
		return a.Disk != "" && a.Size == nil && storageName.MatchString(a.Destination)
	case "detach", "delete":
		return a.Disk != "" && a.Size == nil && a.Destination == ""
	}
	return false
}

func validMount(mount string) bool {
	return path.IsAbs(mount) && path.Clean(mount) == mount && mount != "/" &&
		!strings.ContainsAny(mount, ",\\") && !strings.ContainsFunc(mount, unicode.IsControl)
}

func diskTool(ctx context.Context, t target, req *mcp.CallToolRequest, a diskArgs) (*mcp.CallToolResult, writeResult, error) {
	if !a.valid() || policy.Applies(t.gate.cfg.DisabledTools, "lxc_disk."+a.Action) {
		return nil, writeResult{}, errors.New("check enabled disk action, required fields and guest path")
	}
	if a.Action == "list" {
		ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		c, err := a.resolve(ctx, t)
		if err != nil {
			return nil, writeResult{}, err
		}
		cfg, err := t.guestConfig(ctx, c.Node, c.ID)
		if err != nil {
			return nil, writeResult{}, err
		}
		return nil, writeResult{Status: "completed", Connection: t.name, ID: c.ID, Node: c.Node, Disks: t.visibleDisks(cfg)}, nil
	}
	op := &diskChange{target: t, args: a}
	started := time.Now()
	result, out, err := t.write(ctx, req, op, a.writeOptions)
	if err == nil && a.Action == "move" && (out.Status == "failed" || out.Status == "unknown") {
		// A failed copy can leave the destination attached. Never resubmit it.
		timeout, _ := a.writeOptions.duration()
		read, cancel := context.WithDeadline(ctx, started.Add(timeout))
		defer cancel()
		if err := op.observe(read, &out); err != nil {
			out.Warnings = append(out.Warnings, "Disk state unavailable. Inspect lxc_disk list before retrying.")
		}
		return toolFailure(out)
	}
	return result, out, err
}

type diskChange struct {
	target
	args     diskArgs
	source   volume
	slot     int
	hostname string
	pool     string
}

func (op *diskChange) Plan(ctx context.Context) (policy.Plan, error) {
	state, err := op.inspectGuest(ctx, op.args.existingArgs)
	if err != nil {
		return policy.Plan{}, err
	}
	p, cfg, d := state.Plan, state.current, op.args
	if !maps.Equal(cfg.volumeSpecs, state.next.volumeSpecs) {
		return policy.Plan{}, errors.New("resolve pending volume changes first")
	}
	op.hostname = cfg.Hostname
	op.pool = p.Pool
	if d.Action == "move" || d.Action == "detach" || d.Action == "delete" {
		if state.protected() {
			return policy.Plan{}, errors.New("guest protection enabled")
		}
		if err := state.guest.refresh(ctx, op.client, nil); err != nil {
			return policy.Plan{}, err
		}
		if state.guest.Status != "stopped" {
			return policy.Plan{}, errors.New("stop the container before moving, detaching or deleting a volume")
		}
	}
	return op.planVolume(ctx, p, cfg)
}

func (op *diskChange) planVolume(ctx context.Context, p policy.Plan, cfg guestConfig) (policy.Plan, error) {
	d := op.args
	var effect, store string
	var required int64
	if d.Action == "add" {
		for _, v := range cfg.Volumes {
			if v.Mount == d.Mount {
				return policy.Plan{}, errors.New("mount path already in use")
			}
		}
		op.slot = 0
		for op.slot < 256 && cfg.volumeSpecs[op.mountKey()] != "" {
			op.slot++
		}
		if op.slot == 256 {
			return policy.Plan{}, errors.New("no free mount slot")
		}
		store, required = d.Storage, int64(*d.Size)<<30
		p.After.Disks = append(p.After.Disks, *d.Size)
		effect = fmt.Sprintf("allocate %s on %s at %q (%d GiB)", op.mountKey(), store, d.Mount, *d.Size)
	} else {
		disks := cfg.disks()
		index := slices.IndexFunc(disks, func(v volume) bool { return v.Key == d.Disk })
		if index < 0 || !op.gate.cfg.Connections[op.name].Storages.Allows(disks[index].Store) {
			return policy.Plan{}, errors.New("select an allowed managed volume using lxc_disk list")
		}
		v := disks[index]
		op.source = v
		unused := strings.HasPrefix(v.Key, "unused")
		if unused != (d.Action == "delete") {
			return policy.Plan{}, errors.New("only delete accepts unused volumes, and it requires one")
		}
		switch d.Action {
		case "resize":
			store, required = v.Store, (int64(*d.Size)<<30)-v.Bytes
			if required <= 0 {
				return policy.Plan{}, errors.New("new disk size must exceed the current size")
			}
			p.After.Disks[index] = *d.Size
			effect = fmt.Sprintf("grow %s to %d GiB", v.Key, *d.Size)
		case "move":
			store, required = d.Destination, v.Bytes
			if store == v.Store {
				return policy.Plan{}, errors.New("choose a different target storage")
			}
			p.After.Disks = append(p.After.Disks, v.gib())
			effect = fmt.Sprintf("move %s to %s, retain %s as unused", v.Key, store, v.ID)
		case "detach":
			if v.Key == "rootfs" {
				return policy.Plan{}, errors.New("cannot detach rootfs")
			}
			effect = fmt.Sprintf("detach %s from %q, retain %s as unused", v.Key, v.Mount, v.ID)
		case "delete":
			if d.VolumeID != v.ID {
				return policy.Plan{}, errors.New("unused volume changed, refresh lxc_disk list")
			}
			for key, spec := range cfg.volumeSpecs {
				_, id, _ := volumeIdentity(spec)
				if key != v.Key && id == v.ID {
					return policy.Plan{}, errors.New("volume is still referenced")
				}
			}
			if op.gate.cfg.Connections[op.name].Limits.Disk > 0 {
				p.After.Disks = slices.Delete(p.After.Disks, index, index+1)
			} else if err := op.sizeUnused(ctx, p.Node, p.VMID, []volume{v}); err != nil {
				return policy.Plan{}, err
			}
			effect = fmt.Sprintf("permanently delete %s (%s)", v.Key, v.ID)
		}
	}
	if d.Action == "move" || d.Action == "detach" {
		if err := op.verifySource(ctx, p); err != nil {
			return policy.Plan{}, err
		}
	}
	if store != "" {
		if err := op.checkDiskSpace(ctx, p.Node, store, required); err != nil {
			return policy.Plan{}, err
		}
		p.Storages = append(p.Storages, store)
	}
	p.Steps = []policy.Step{{Action: "lxc_disk." + d.Action, Effect: effect}}
	return p, nil
}

func (op *diskChange) mountKey() string { return "mp" + strconv.Itoa(op.slot) }

func (cfg guestConfig) disks() []volume {
	return slices.Concat(cfg.Volumes, cfg.Unused)
}

func (t target) visibleDisks(cfg guestConfig) []volume {
	allowed := t.gate.cfg.Connections[t.name].Storages
	return slices.DeleteFunc(cfg.disks(), func(v volume) bool { return !allowed.Allows(v.Store) })
}

func (op *diskChange) VerifyStep(ctx context.Context, p policy.Plan, _ int, out *writeResult) error {
	if err := op.observe(ctx, out); err != nil {
		return err
	}
	d, source := op.args, op.source
	var now volume
	retained := false
	for _, v := range out.Disks {
		if v.Key == d.Disk || d.Action == "add" && v.Key == op.mountKey() {
			now = v
		}
		if v.ID == source.ID && strings.HasPrefix(v.Key, "unused") {
			retained = true
		}
	}
	switch d.Action {
	case "add":
		matches := func(v volume) bool {
			return v.Key == op.mountKey() && v.Store == d.Storage && v.Mount == d.Mount && v.Bytes == int64(*d.Size)<<30
		}
		if matches(now) {
			return nil
		}
		if now.Key == "" && out.Observed.Container.Status == "running" {
			next, err := op.readConfig(ctx, p.Node, p.VMID, false)
			if err == nil && next.Hostname == op.hostname {
				for _, v := range op.visibleDisks(next) {
					if matches(v) {
						out.PendingDisks = []volume{v}
						out.Restart = new(true)
						return nil
					}
				}
			}
		}
	case "resize":
		if now.ID == source.ID && now.sameMount(source) && now.Bytes == int64(*d.Size)<<30 {
			return nil
		}
	case "detach":
		if now.Key == "" && retained {
			return op.verifySource(ctx, p)
		}
	case "move":
		if now.Store == d.Destination && now.sameMount(source) && now.Bytes == source.Bytes && retained {
			return op.verifySource(ctx, p)
		}
	case "delete":
		sizes, err := op.storageVolumes(ctx, p.Node, p.VMID, source.Store)
		_, exists := sizes[source.ID]
		if err == nil && !exists && !slices.ContainsFunc(out.Disks, func(v volume) bool { return v.ID == source.ID }) {
			return nil
		}
	}
	return errors.New("disk changes not verified")
}

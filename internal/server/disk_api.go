package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
)

func (op *diskChange) ApplyStep(ctx context.Context, p policy.Plan, _ int) (string, error) {
	d, id := op.args, strconv.FormatInt(p.VMID, 10)
	api := nodes.New(op.client)
	params := nodes.UpdateLxcConfigParams{Digest: &p.Digest}
	switch d.Action {
	case "resize":
		return op.resize(ctx, p.Node, id, d.Disk, *d.Size, p.Digest)
	case "move":
		raw, err := api.CreateLxcMoveVolume(ctx, p.Node, id, &nodes.CreateLxcMoveVolumeParams{Digest: &p.Digest, Volume: d.Disk, Storage: &d.Destination})
		return op.taskResponse(p.Node, "move_volume", id, raw, err)
	case "add":
		params.Mp = map[int]string{op.slot: fmt.Sprintf("%s:%d,mp=%s", d.Storage, *d.Size, d.Mount)}
	case "detach", "delete":
		params.Delete = &d.Disk
	default:
		return "", errors.New("unknown disk action")
	}
	return "", api.UpdateLxcConfig(ctx, p.Node, id, &params)
}

func (t target) resize(ctx context.Context, node, id, disk string, size int, digest string) (string, error) {
	raw, err := nodes.New(t.client).UpdateLxcResize(ctx, node, id, &nodes.UpdateLxcResizeParams{Disk: disk, Size: strconv.Itoa(size) + "G", Digest: &digest})
	return t.taskResponse(node, "resize", id, raw, err)
}

func (op *diskChange) observe(ctx context.Context, out *writeResult) error {
	if err := op.observeGuest(ctx, op.pool, nil, out); err != nil {
		return err
	}
	cfg, err := op.guestConfig(ctx, out.Node, out.ID)
	if err != nil || cfg.Hostname != op.hostname || cfg.Template.Bool() || out.Observed.Container.Name != op.hostname {
		out.Observed = nil
		out.Restart = nil
		return errors.New("cannot inspect disks")
	}
	out.Disks = op.visibleDisks(cfg)
	return nil
}

// PVE unused entries only contain a volume ID. Obtain sizes once per store.
func (t target) sizeUnused(ctx context.Context, node string, id int64, unused []volume) error {
	cache := map[string]map[string]storedVolume{}
	for i, v := range unused {
		if cache[v.Store] == nil {
			sizes, err := t.storageVolumes(ctx, node, id, v.Store)
			if err != nil {
				return err
			}
			cache[v.Store] = sizes
		}
		size := cache[v.Store][v.ID].bytes
		if size <= 0 || size > 1<<62 {
			return errors.New("cannot establish unused volume size")
		}
		unused[i].Bytes = size
	}
	return nil
}

type storedVolume struct {
	bytes  int64
	linked bool
}

func (t target) storageVolumes(ctx context.Context, node string, id int64, store string) (map[string]storedVolume, error) {
	if !t.gate.cfg.Connections[t.name].Storages.Allows(store) {
		return nil, errors.New("storage outside allowed scope")
	}
	rows, err := nodes.New(t.client).ListStorageContent(ctx, node, store, &nodes.ListStorageContentParams{Vmid: &id})
	invalid := errors.New("cannot read storage inventory")
	if err != nil || rows == nil || *rows == nil {
		return nil, invalid
	}
	sizes := map[string]storedVolume{}
	for _, row := range *rows {
		var item struct {
			Volid, Parent string
			Size          int64
			VMID          json.Number
		}
		if json.Unmarshal(row, &item) != nil || item.Volid == "" {
			return nil, invalid
		}
		if _, duplicate := sizes[item.Volid]; duplicate {
			return nil, invalid
		}
		// Even a row with an unknown or mismatched owner proves the volume still exists.
		if item.VMID.String() != strconv.FormatInt(id, 10) {
			item.Size = 0
		}
		sizes[item.Volid] = storedVolume{bytes: item.Size, linked: item.Parent != ""}
	}
	return sizes, nil
}

func (op *diskChange) verifySource(ctx context.Context, p policy.Plan) error {
	sizes, err := op.storageVolumes(ctx, p.Node, p.VMID, op.source.Store)
	if err != nil || sizes[op.source.ID].bytes != op.source.Bytes {
		return errors.New("cannot verify original volume and size in storage")
	}
	return nil
}

func (t target) checkDiskSpace(ctx context.Context, node, store string, required int64) error {
	n := proxmox.Node{Name: node}
	if err := n.InspectStorage(ctx, nodes.New(t.client), t.gate.cfg.Connections[t.name].Storages); err != nil {
		return err
	}
	if len(n.Stores("rootdir", store, required)) == 0 {
		return errors.New("storage unavailable or insufficient space")
	}
	return nil
}

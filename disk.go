package main

import (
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

type diskArgs struct {
	existingArgs
	writeOptions
	Action string `json:"action" jsonschema:"list or resize"`
	Disk   string `json:"disk,omitempty" jsonschema:"rootfs or an attached mpN volume"`
	Size   *int   `json:"size,omitempty" jsonschema:"Absolute size in GiB for resize"`
}

func diskTool(ctx context.Context, t target, req *mcp.CallToolRequest, a diskArgs) (*mcp.CallToolResult, writeResult, error) {
	if a.Action == "resize" {
		op := &guestChange{target: t, existingArgs: a.existingArgs, disk: &a}
		return t.write(ctx, req, op, a.writeOptions)
	}
	if a.Action != "list" || applies(t.gate.cfg.DisabledTools, "lxc_disk.list") {
		return nil, writeResult{}, errors.New("unsupported or disabled disk action")
	}
	if a.Size != nil || a.Disk != "" || a.writeOptions != (writeOptions{}) {
		return nil, writeResult{}, errors.New("list only accepts a target")
	}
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
	disks := t.visibleDisks(cfg.Volumes)
	return nil, writeResult{Status: "completed", Connection: t.name, ID: c.ID, Node: c.Node, Disks: disks}, nil
}

func (op *guestChange) planResize(ctx context.Context, p changePlan, current, next guestConfig) (changePlan, error) {
	d := op.disk
	if d.Size == nil || *d.Size <= 0 || *d.Size > 1<<32 || !maps.Equal(current.volumeSpecs, next.volumeSpecs) {
		return changePlan{}, errors.New("provide a positive absolute disk size and resolve pending volume changes")
	}
	index := slices.IndexFunc(current.Volumes, func(v volume) bool { return v.Key == d.Disk })
	if index < 0 {
		return changePlan{}, errors.New("select a managed disk using lxc_disk list")
	}
	v := current.Volumes[index]
	op.volumeID, _, _ = strings.Cut(current.volumeSpecs[d.Disk], ",")
	growth := (int64(*d.Size) << 30) - v.Bytes
	if growth <= 0 {
		return changePlan{}, errors.New("new disk size must exceed the current size")
	}
	n := nodeInfo{Name: p.Node}
	if err := n.inspectStorage(ctx, nodes.New(op.client), op.gate.cfg.Connections[op.name].Storages); err != nil {
		return changePlan{}, err
	}
	if len(stores(n, "rootdir", v.Store, growth)) == 0 {
		return changePlan{}, errors.New("storage unavailable or insufficient space")
	}
	p.After.Disks[index] = *d.Size
	p.Steps = []step{{"lxc_disk.resize", fmt.Sprintf("grow %s to %d GiB", v.Key, *d.Size)}}
	return p, nil
}

func (t target) resize(ctx context.Context, node, id, disk string, size int, digest string) (string, error) {
	raw, err := nodes.New(t.client).UpdateLxcResize(ctx, node, id, &nodes.UpdateLxcResizeParams{Disk: disk, Size: strconv.Itoa(size) + "G", Digest: &digest})
	return t.taskResponse(node, "resize", id, raw, err)
}

func (t target) visibleDisks(disks []volume) []volume {
	allowed := t.gate.cfg.Connections[t.name].Storages
	return slices.DeleteFunc(disks, func(v volume) bool { return !allowed.allows(v.Store) })
}

func (op *guestChange) verifyResize(ctx context.Context, p changePlan, out *writeResult) error {
	current, err := op.guestConfig(ctx, p.Node, p.VMID)
	if err != nil {
		return err
	}
	out.Disks = op.visibleDisks(current.Volumes)
	d := op.disk
	id, _, _ := strings.Cut(current.volumeSpecs[d.Disk], ",")
	if id != op.volumeID || !slices.ContainsFunc(out.Disks, func(v volume) bool { return v.Key == d.Disk && v.Bytes == int64(*d.Size)<<30 }) {
		return errors.New("disk size or identity not verified")
	}
	return nil
}

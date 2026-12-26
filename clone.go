package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
)

type cloneState struct {
	source   int64
	growTo   int64
	params   nodes.CreateLxcCloneParams
	update   nodes.UpdateLxcConfigParams
	expected guestConfig
	digest   string
}

func (op *creation) template(ctx context.Context, r preset) (containerInfo, error) {
	items, err := visibleContainers(ctx, op.target, r.Node)
	if err != nil {
		return containerInfo{}, err
	}
	var matches []containerInfo
	id, err := strconv.ParseInt(r.Template, 10, 64)
	for _, c := range items {
		if c.template && (err == nil && id == c.ID || err != nil && r.Template == c.Name) {
			matches = append(matches, c)
		}
	}
	if len(matches) != 1 || matches[0].Status != "stopped" {
		return containerInfo{}, errors.New("select one visible stopped template by VMID or exact name")
	}
	return matches[0], nil
}

func (op *creation) planClone(ctx context.Context, r preset, info inventory) (changePlan, error) {
	src, err := op.template(ctx, r)
	if err != nil {
		return changePlan{}, err
	}
	nodeIndex := slices.IndexFunc(info.Nodes, func(n nodeInfo) bool { return n.Name == src.Node })
	if nodeIndex < 0 || !strings.HasPrefix(info.Nodes[nodeIndex].Version, "9.") {
		return changePlan{}, errors.New("template requires an online Proxmox VE 9 node")
	}
	n := info.Nodes[nodeIndex]
	original, err := op.guestConfig(ctx, n.Name, src.ID)
	if err != nil {
		return changePlan{}, err
	}
	if !original.Template.Bool() || src.Name != "" && original.Hostname != src.Name {
		return changePlan{}, errors.New("template identity changed")
	}
	if r.Unprivileged != nil && *r.Unprivileged != original.Unprivileged.Bool() {
		return changePlan{}, errors.New("cloning cannot change privilege mode")
	}
	if op.args.Networks != nil {
		return changePlan{}, errors.New("clones inherit networking, omit networks")
	}
	linked := op.args.CloneMode == "linked"
	if linked {
		if op.args.Storage != "" {
			return changePlan{}, errors.New("linked clones inherit storage")
		}
		r.Storage = ""
		feature, err := nodes.New(op.client).ListLxcFeature(ctx, n.Name, strconv.FormatInt(src.ID, 10), &nodes.ListLxcFeatureParams{Feature: "clone"})
		if err != nil || !feature.HasFeature.Bool() || feature.Nodes != nil && !slices.Contains(feature.Nodes, n.Name) {
			return changePlan{}, errors.New("linked clone unavailable for this template")
		}
	}
	id, err := op.nextID(ctx)
	if err != nil {
		return changePlan{}, err
	}
	if id == src.ID {
		return changePlan{}, errors.New("new VMID must differ from the template")
	}
	before := original.allocation(n.Cores)
	after := before
	after.Disks = slices.Clone(before.Disks)
	after.Cores = cmp.Or(r.Cores, before.Cores)
	after.Memory = cmp.Or(r.Memory, before.Memory)
	after.Swap = value(r.Swap, before.Swap)
	after.Disks[0] = cmp.Or(r.Disk, before.Disks[0])
	if after.Disks[0] < before.Disks[0] {
		return changePlan{}, errors.New("cannot shrink the template root disk")
	}
	if !n.fits(after.Cores, after.Memory) {
		return changePlan{}, errors.New("insufficient node capacity")
	}
	// The clone exists with its inherited settings before overrides apply.
	if err := op.gate.cfg.Connections[op.name].Limits.check(before); err != nil {
		return changePlan{}, err
	}
	plan := changePlan{Node: n.Name, VMID: id, Pool: r.Pool, Before: before, After: after, Digest: original.Digest, Bridges: original.Bridges}
	clone := &cloneState{source: src.ID, expected: original, params: nodes.CreateLxcCloneParams{Newid: id, Hostname: &op.args.Hostname, Full: new(!linked)}}
	if r.Disk != 0 && int64(r.Disk)<<30 > original.Volumes[0].Bytes {
		clone.growTo = int64(r.Disk) << 30
	}
	if r.Pool != "" {
		clone.params.Pool = &r.Pool
	}
	if r.Storage != "" {
		clone.params.Storage = &r.Storage
	}
	if err := clone.planStorage(&plan, n, r.Storage); err != nil {
		return changePlan{}, err
	}
	for _, bridge := range plan.Bridges {
		if !slices.Contains(n.Bridges, bridge) {
			return changePlan{}, errors.New("inherited bridge unavailable")
		}
	}
	clone.addSteps(&plan, r, op.args)
	op.clone, op.settings = clone, r
	return plan, nil
}

func (op *creation) verifyClone(ctx context.Context, p changePlan, action string) error {
	actual, err := op.guestConfig(ctx, p.Node, p.VMID)
	if err != nil {
		return err
	}
	state := op.clone
	expected := &state.expected
	switch action {
	case "lxc_update":
		if state.update.Cores != nil {
			expected.Cores = p.After.Cores
		}
		expected.Memory, expected.Swap = p.After.Memory, p.After.Swap
		if state.update.Onboot != nil {
			expected.Onboot = actual.Onboot
			if actual.Onboot.Bool() != *state.update.Onboot {
				return errors.New("onboot was not applied")
			}
		}
	case "lxc_disk.resize":
		expected.Volumes[0].Bytes = int64(p.After.Disks[0]) << 30
	}
	if actual.Template.Bool() || actual.Hostname != op.args.Hostname || actual.Unprivileged != expected.Unprivileged || actual.Onboot != expected.Onboot ||
		actual.Cores != expected.Cores || actual.Memory != expected.Memory || actual.Swap != expected.Swap ||
		!slices.Equal(actual.Volumes, expected.Volumes) || !slices.Equal(actual.Bridges, expected.Bridges) {
		return errors.New("clone differs from the checked plan")
	}
	state.digest = actual.Digest
	return nil
}

func (c *cloneState) planStorage(p *changePlan, n nodeInfo, override string) error {
	required := map[string]int64{}
	for i, v := range c.expected.Volumes {
		dest := cmp.Or(override, v.Store)
		p.Storages = append(p.Storages, v.Store, dest)
		c.expected.Volumes[i].Store = dest
		size := v.Bytes
		if i == 0 && c.growTo > 0 {
			size = c.growTo
		}
		if !*c.params.Full {
			size -= v.Bytes
		}
		if size > math.MaxInt64-required[dest] {
			return errors.New("requested storage exceeds supported size")
		}
		required[dest] += size
	}
	for store, size := range required {
		if len(stores(n, "rootdir", store, size)) == 0 {
			return errors.New("clone storage unavailable or insufficient space")
		}
	}
	return nil
}

func resourceUpdate(before, after allocation, previous bool, onboot *bool) (nodes.UpdateLxcConfigParams, []string) {
	var update nodes.UpdateLxcConfigParams
	var changes []string
	if after.Cores != before.Cores {
		update.Cores = new(int64(after.Cores))
		changes = append(changes, fmt.Sprintf("%d cores", after.Cores))
	}
	if after.Memory != before.Memory {
		update.Memory = new(int64(after.Memory))
		changes = append(changes, fmt.Sprintf("%d MiB memory", after.Memory))
	}
	if after.Swap != before.Swap {
		update.Swap = new(int64(after.Swap))
		changes = append(changes, fmt.Sprintf("%d MiB swap", after.Swap))
	}
	if onboot != nil && *onboot != previous {
		update.Onboot = onboot
		changes = append(changes, fmt.Sprintf("onboot=%t", *onboot))
	}
	return update, changes
}

func (clone *cloneState) addSteps(plan *changePlan, r preset, args createArgs) {
	before, after := plan.Before, plan.After
	mode := cmp.Or(args.CloneMode, "full")
	effect := fmt.Sprintf("%s clone of template %d as %s in pool %q, storage %s, %d cores, %d MiB memory, root %d GiB (rounded up), bridges %v", mode, clone.source, args.Hostname, r.Pool, cmp.Or(r.Storage, "inherited"), before.Cores, before.Memory, before.Disks[0], plan.Bridges)
	plan.Steps = []step{{"lxc_create", effect}}
	// An explicit core count pins a limit even when it matches today's node size.
	updateBefore := before
	if r.Cores != 0 {
		updateBefore.Cores = clone.expected.Cores
	}
	update, changes := resourceUpdate(updateBefore, after, clone.expected.Onboot.Bool(), r.Onboot)
	clone.update = update
	if len(changes) > 0 {
		plan.Steps = append(plan.Steps, step{"lxc_update", "set " + strings.Join(changes, ", ")})
	}
	if clone.growTo > 0 {
		plan.Steps = append(plan.Steps, step{"lxc_disk.resize", fmt.Sprintf("grow rootfs to %d GiB", r.Disk)})
	}
	if *r.Start {
		plan.Steps = append(plan.Steps, step{"lxc_power.start", "start the new container"})
	}
}

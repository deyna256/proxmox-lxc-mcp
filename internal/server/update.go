package server

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func resourceUpdate(before, after policy.Allocation, previous bool, onboot *bool) (nodes.UpdateLxcConfigParams, []string) {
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

type existingArgs struct {
	clusterArgs
	ID   *int64 `json:"id,omitempty"`
	Name string `json:"name,omitempty"`
}

func (a existingArgs) resolve(ctx context.Context, t target) (containerInfo, error) {
	g := getArgs{ID: a.ID, Name: a.Name}
	g.clusterArgs = a.clusterArgs
	return g.resolve(ctx, t)
}

type updateArgs struct {
	existingArgs
	writeOptions
	Hostname    *string  `json:"hostname,omitempty"`
	Cores       *int     `json:"cores,omitempty"`
	Memory      *int     `json:"memory,omitempty"`
	Swap        *int     `json:"swap,omitempty"`
	Onboot      *bool    `json:"onboot,omitempty"`
	Description *string  `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

func updateTool(ctx context.Context, t target, req *mcp.CallToolRequest, a updateArgs) (*mcp.CallToolResult, writeResult, error) {
	op := &guestChange{target: t, args: a}
	return t.write(ctx, req, op, a.writeOptions)
}

type guestChange struct {
	target
	args   updateArgs
	params nodes.UpdateLxcConfigParams
}

type guestPlan struct {
	policy.Plan
	guest         containerInfo
	current, next guestConfig
}

func (s guestPlan) protected() bool { return s.current.Protection.Bool() || s.next.Protection.Bool() }

func (op target) inspectGuest(ctx context.Context, a existingArgs) (guestPlan, error) {
	c, err := a.resolve(ctx, op)
	if err != nil {
		return guestPlan{}, err
	}
	if c.template {
		return guestPlan{}, errors.New("select a container instead of a template")
	}
	current, err := op.guestConfig(ctx, c.Node, c.ID)
	if err != nil {
		return guestPlan{}, err
	}
	// Compare with the effective state for approvals but preserve unrelated
	// pending settings and apply limits to the resulting configuration.
	next, err := op.readConfig(ctx, c.Node, c.ID, false)
	if err != nil || current.Digest != next.Digest || current.Template.Bool() || next.Template.Bool() || c.Name != "" && current.Hostname != c.Name {
		return guestPlan{}, errors.New("guest configuration changed, refresh lxc_get")
	}
	nodeCores, err := op.nodeCores(ctx, c.Node, current.Cores == 0 || next.Cores == 0)
	if err != nil {
		return guestPlan{}, err
	}
	p := policy.Plan{Node: c.Node, VMID: c.ID, Pool: c.Pool, Digest: current.Digest, Before: current.allocation(nodeCores), After: next.allocation(nodeCores)}
	includeConfig(&p, current)
	includeConfig(&p, next)
	if op.gate.cfg.Connections[op.name].Limits.Disk > 0 {
		if err := op.sizeUnused(ctx, p.Node, p.VMID, next.Unused); err != nil {
			return guestPlan{}, err
		}
		for _, v := range next.Unused {
			p.After.Disks = append(p.After.Disks, v.gib())
		}
	}
	return guestPlan{p, c, current, next}, nil
}

func (op *guestChange) Plan(ctx context.Context) (policy.Plan, error) {
	state, err := op.inspectGuest(ctx, op.args.existingArgs)
	if err != nil {
		return policy.Plan{}, err
	}
	return op.planUpdate(state.Plan, state.next)
}

var tagPattern = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_+.-]*$`)

func (op *guestChange) planUpdate(p policy.Plan, next guestConfig) (policy.Plan, error) {
	a := op.args
	if value(a.Cores, 1) < 1 || value(a.Cores, 1) > 8192 || value(a.Memory, 16) < 16 || value(a.Swap, 0) < 0 {
		return policy.Plan{}, errors.New("invalid cores, memory or swap")
	}
	previous := p.After
	p.After.Cores = value(a.Cores, previous.Cores)
	p.After.Memory = value(a.Memory, previous.Memory)
	p.After.Swap = value(a.Swap, previous.Swap)
	if a.Cores != nil {
		previous.Cores = next.Cores
	}
	params, changes := resourceUpdate(previous, p.After, next.Onboot.Bool(), a.Onboot)
	if a.Hostname != nil {
		if !validHostname(*a.Hostname) {
			return policy.Plan{}, errors.New("invalid hostname")
		}
		params.Hostname = a.Hostname
		changes = append(changes, "hostname "+*a.Hostname)
	}
	if a.Description != nil {
		if utf8.RuneCountInString(*a.Description) > 8192 {
			return policy.Plan{}, errors.New("description exceeds 8192 characters")
		}
		params.Description = a.Description
		changes = append(changes, fmt.Sprintf("description (%d characters)", utf8.RuneCountInString(*a.Description)))
	}
	if a.Tags != nil {
		for _, tag := range a.Tags {
			if !tagPattern.MatchString(tag) {
				return policy.Plan{}, errors.New("invalid tag")
			}
		}
		params.Tags = new(strings.Join(a.Tags, ";"))
		changes = append(changes, fmt.Sprintf("tags (%d entries)", len(a.Tags)))
	}
	if len(changes) == 0 {
		return policy.Plan{}, errors.New("supply at least one changed setting")
	}
	p.Steps = []policy.Step{{Action: "lxc_update", Effect: "set " + strings.Join(changes, ", ")}}
	op.params = params
	return p, nil
}

func (op *guestChange) ApplyStep(ctx context.Context, p policy.Plan, _ int) (string, error) {
	id := strconv.FormatInt(p.VMID, 10)
	op.params.Digest = &p.Digest
	return "", nodes.New(op.client).UpdateLxcConfig(ctx, p.Node, id, &op.params)
}

func (op *guestChange) VerifyStep(ctx context.Context, p policy.Plan, _ int, out *writeResult) error {
	if err := op.observeGuest(ctx, p.Pool, op.params.Hostname, out); err != nil {
		return err
	}
	cfg, err := op.readConfig(ctx, p.Node, p.VMID, false)
	if err != nil {
		return err
	}
	return op.args.verify(cfg)
}

func normalizedTags(tags string) []string {
	values := strings.FieldsFunc(strings.ToLower(tags), func(r rune) bool { return r == ';' || r == ',' || r == ' ' })
	slices.Sort(values)
	return slices.Compact(values)
}

func (a updateArgs) verify(cfg guestConfig) error {
	if a.Cores != nil && cfg.Cores != *a.Cores || a.Memory != nil && cfg.Memory != *a.Memory || a.Swap != nil && cfg.Swap != *a.Swap {
		return errors.New("requested resource change missing")
	}
	if a.Hostname != nil && cfg.Hostname != *a.Hostname || a.Onboot != nil && cfg.Onboot.Bool() != *a.Onboot ||
		a.Description != nil && strings.TrimRight(cfg.Description, "\n") != strings.TrimRight(*a.Description, "\n") ||
		a.Tags != nil && !slices.Equal(normalizedTags(cfg.Tags), normalizedTags(strings.Join(a.Tags, ";"))) {
		return errors.New("requested setting missing")
	}
	return nil
}

func (t target) observeGuest(ctx context.Context, pool string, renamedTo *string, out *writeResult) error {
	a := getArgs{ID: &out.ID, renamedTo: renamedTo}
	a.Node, a.Detail = out.Node, "full"
	details, err := getLXC(ctx, t, a)
	if err != nil || details.Container.Pool != pool || details.Container.template {
		return errors.New("cannot verify guest")
	}
	out.Observed = &details
	out.Restart = new(details.Container.Status == "running" && (len(*details.Pending) > 0 || details.OtherPending || len(details.PendingDelete) > 0))

	return nil
}

func (op target) nodeCores(ctx context.Context, node string, needed bool) (int, error) {
	var nodeCores int
	if needed {
		items, err := proxmox.OnlineNodes(ctx, nodes.New(op.client), op.gate.cfg.Connections[op.name].Nodes, node)
		if err != nil || len(items) != 1 || items[0].Cores <= 0 {
			return 0, errors.New("cannot establish node CPU capacity")
		}
		nodeCores = items[0].Cores
	}

	return nodeCores, nil
}

func includeConfig(p *policy.Plan, cfg guestConfig) {
	p.Bridges = append(p.Bridges, cfg.Bridges...)
	for _, v := range cfg.Unused {
		p.Storages = append(p.Storages, v.Store)
	}
	for _, v := range cfg.Volumes {
		p.Storages = append(p.Storages, v.Store)
	}
}

package server

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
	"github.com/deyna256/proxmox-lxc-mcp/internal/proxmox"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var networkActions = map[string]string{
	"list":   "show applied and pending interfaces",
	"add":    "supply a new interface ID and bridge",
	"update": "supply an existing interface ID and only changed fields",
	"remove": "supply only existing interface IDs",
}

type networkArgs struct {
	existingArgs
	writeOptions
	Action   string    `json:"action"`
	Networks []network `json:"networks,omitempty"`
}

type networkChange struct {
	target
	args     networkArgs
	params   nodes.UpdateLxcConfigParams
	expected map[string]netFields
	hostname string
}

func changeNetworks(ctx context.Context, t target, req *mcp.CallToolRequest, a networkArgs) (*mcp.CallToolResult, writeResult, error) {
	if policy.Applies(t.gate.cfg.DisabledTools, "lxc_network."+a.Action) {
		return nil, writeResult{}, errors.New("network action disabled")
	}
	if a.Action != "list" {
		if len(a.Networks) == 0 || len(a.Networks) > 32 {
			return nil, writeResult{}, errors.New("provide 1 to 32 interfaces")
		}
		return t.write(ctx, req, &networkChange{target: t, args: a}, a.writeOptions)
	}
	if a.Networks != nil || a.writeOptions != (writeOptions{}) {
		return nil, writeResult{}, errors.New("list only accepts a target")
	}
	ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
	defer cancel()
	c, err := a.resolve(ctx, t)
	if err != nil {
		return nil, writeResult{}, err
	}
	out := writeResult{Connection: t.name, Node: c.Node, ID: c.ID, Status: "completed"}
	_, err = t.networkState(ctx, c.Name, &out)
	return nil, out, err
}

func (op *networkChange) Plan(ctx context.Context) (policy.Plan, error) {
	state, err := op.inspectGuest(ctx, op.args.existingArgs)
	if err != nil {
		return policy.Plan{}, err
	}
	p := state.Plan
	op.hostname = state.current.Hostname
	conn := op.gate.cfg.Connections[op.name]
	n := proxmox.Node{Name: p.Node}
	if op.args.Action != "remove" {
		if err := n.InspectBridges(ctx, nodes.New(op.client), conn.Bridges); err != nil {
			return policy.Plan{}, err
		}
	}
	op.params = nodes.UpdateLxcConfigParams{Net: map[int]string{}, Digest: &p.Digest}
	op.expected = maps.Clone(state.next.networks)
	var remove, effects []string
	seen := map[string]bool{}
	for _, net := range op.args.Networks {
		i, err := interfaceIndex(net.ID)
		if err != nil || seen[net.ID] {
			return policy.Plan{}, errors.New("expected unique interfaces net0 through net31")
		}
		seen[net.ID] = true
		old, exists := state.next.networks[net.ID]
		current := state.current.networks[net.ID]
		if exists && (!conn.Bridges.Allows(current["bridge"]) || !conn.Bridges.Allows(old["bridge"])) {
			return policy.Plan{}, errors.New("bridge outside allowed scope")
		}
		needsExisting := op.args.Action != "add"
		if exists != needsExisting || (current != nil) != needsExisting {
			return policy.Plan{}, errors.New("interface missing, already present or awaiting addition or removal")
		}
		if op.args.Action == "remove" {
			if net != (network{ID: net.ID}) {
				return policy.Plan{}, errors.New("remove accepts only interface IDs")
			}
			remove = append(remove, net.ID)
			delete(op.expected, net.ID)
			effects = append(effects, "remove "+net.ID)
			continue
		}
		fields, parts, err := net.merge(i, old)
		if err != nil {
			return policy.Plan{}, err
		}
		bridge := fields["bridge"]
		if !slices.Contains(n.Bridges, bridge) {
			return policy.Plan{}, errors.New("select an active allowed bridge")
		}
		p.Bridges = append(p.Bridges, bridge)
		op.params.Net[i] = fields.encode()
		op.expected[net.ID] = fields
		if !maps.Equal(current, old) {
			// Show any pending settings this update would carry forward without exposing raw options.
			pending, err := fields.network(net.ID)
			if err != nil {
				return policy.Plan{}, err
			}
			parts, err = pending.settings()
			if err != nil {
				return policy.Plan{}, err
			}
			effects = append(effects, "carry forward pending settings on "+net.ID)
		}
		effects = append(effects, fmt.Sprintf("%s %s: %s", op.args.Action, net.ID, parts.encode()))
	}
	if len(remove) > 0 {
		op.params.Delete = new(strings.Join(remove, ","))
	}
	if err := uniqueInterfaces(op.expected); err != nil {
		return policy.Plan{}, err
	}
	p.Steps = []policy.Step{{Action: "lxc_network." + op.args.Action, Effect: strings.Join(effects, ". ") + ". Connectivity may be interrupted."}}
	return p, nil
}

func (op *networkChange) ApplyStep(ctx context.Context, p policy.Plan, _ int) (string, error) {
	return "", nodes.New(op.client).UpdateLxcConfig(ctx, p.Node, strconv.FormatInt(p.VMID, 10), &op.params)
}

func (op *networkChange) VerifyStep(ctx context.Context, p policy.Plan, _ int, out *writeResult) error {
	if err := op.observeGuest(ctx, p.Pool, nil, out); err != nil {
		return err
	}
	if out.Observed.Container.Name != op.hostname {
		out.Observed = nil
		out.Restart = nil
		return errors.New("guest identity changed")
	}
	actual, err := op.networkState(ctx, op.hostname, out)
	if err != nil {
		return err
	}
	if len(actual) != len(op.expected) {
		return errors.New("unexpected interface count")
	}
	for id, want := range op.expected {
		if !want.matches(actual[id]) {
			return errors.New("interface settings not verified")
		}
	}
	return nil
}

func (t target) networkState(ctx context.Context, hostname string, out *writeResult) (map[string]netFields, error) {
	current, _, err := t.configFields(ctx, out.Node, out.ID, true)
	if err != nil {
		return nil, err
	}
	next, _, err := t.configFields(ctx, out.Node, out.ID, false)
	if err != nil || current.Digest != next.Digest || hostname != "" && current.Hostname != hostname {
		return nil, errors.New("guest changed, refresh network list")
	}
	allowed := t.gate.cfg.Connections[t.name].Bridges
	applied := []network{}
	for i := range 32 {
		id := "net" + strconv.Itoa(i)
		before, after := current.networks[id], next.networks[id]
		if before != nil && allowed.Allows(before["bridge"]) {
			net, err := before.network(id)
			if err != nil {
				return nil, err
			}
			applied = append(applied, net)
			if after == nil {
				out.PendingRemovals = append(out.PendingRemovals, id)
			}
		}
		if after != nil && !maps.Equal(before, after) && allowed.Allows(after["bridge"]) {
			net, err := after.network(id)
			if err != nil {
				return nil, err
			}
			out.PendingNetworks = append(out.PendingNetworks, net)
		}
	}
	out.Networks = &applied
	if out.Observed != nil && out.Observed.Container.Status == "running" && len(out.PendingNetworks)+len(out.PendingRemovals) > 0 {
		out.Restart = new(true)
	}
	return next.networks, nil
}

func (net network) merge(index int, old netFields) (netFields, netFields, error) {
	if old == nil {
		if net.Bridge == "" {
			return nil, nil, errors.New("add requires a bridge")
		}
		if net.Name == "" {
			net.Name = "eth" + strconv.Itoa(index)
		}
	}
	parts, err := net.settings()
	if err != nil {
		return nil, nil, err
	}
	fields := netFields{}
	maps.Copy(fields, old)
	maps.Copy(fields, parts)
	if maps.Equal(fields, old) {
		return nil, nil, errors.New("supply a changed network setting")
	}

	return fields, parts, nil
}

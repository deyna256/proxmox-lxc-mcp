package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type transition struct {
	before, after, effect string
}

var powerActions = map[string]transition{
	"start":    {"stopped", "running", "start"},
	"shutdown": {"running", "stopped", "shut down gracefully without escalation"},
	"stop":     {"running", "stopped", "stop immediately, unsaved data may be lost"},
	"restart":  {"running", "running", "restart with downtime"},
}

type lifecycle struct {
	transition
	target
	existingArgs
	action   string
	hostname string
}

type powerArgs struct {
	existingArgs
	writeOptions
	Action string `json:"action"`
}

type deleteArgs struct {
	existingArgs
	writeOptions
}

func powerTool(ctx context.Context, t target, req *mcp.CallToolRequest, a powerArgs) (*mcp.CallToolResult, writeResult, error) {
	change, ok := powerActions[a.Action]
	if !ok {
		return nil, writeResult{}, errors.New("unknown power action")
	}
	op := &lifecycle{target: t, existingArgs: a.existingArgs, action: "lxc_power." + a.Action, transition: change}
	return t.write(ctx, req, op, a.writeOptions)
}

func deleteTool(ctx context.Context, t target, req *mcp.CallToolRequest, a deleteArgs) (*mcp.CallToolResult, writeResult, error) {
	op := &lifecycle{target: t, existingArgs: a.existingArgs, action: "lxc_delete",
		transition: transition{before: "stopped", effect: "permanently remove container and managed disks, preserve separate backups"}}
	return t.write(ctx, req, op, a.writeOptions)
}

func (op *lifecycle) Plan(ctx context.Context) (changePlan, error) {
	state, err := op.inspectGuest(ctx, op.existingArgs)
	if err != nil {
		return changePlan{}, err
	}
	c, p := state.guest, state.changePlan
	if err := c.refresh(ctx, op.client, nil); err != nil {
		return changePlan{}, err
	}
	if c.Name == "" || c.Name != state.current.Hostname {
		return changePlan{}, errors.New("cannot establish guest identity")
	}
	op.hostname = c.Name
	p.UID = c.uid
	if !c.unmanaged {
		return changePlan{}, errors.New("cannot confirm that the container is outside HA management")
	}
	if op.action == "lxc_delete" {
		if state.current.Protection.Bool() || state.next.Protection.Bool() {
			return changePlan{}, errors.New("deletion protection enabled")
		}
		for _, config := range []guestConfig{state.current, state.next} {
			for _, store := range config.unusedStores {
				if store == "" {
					return changePlan{}, errors.New("cannot establish unused disk storage")
				}
				p.Storages = append(p.Storages, store)
			}
		}
	}
	if c.Status != op.before {
		return changePlan{}, fmt.Errorf("action requires a %s container", op.before)
	}
	p.Previous = c.Status
	p.Steps = []step{{op.action, fmt.Sprintf("%s (%s): %s", c.Name, c.Status, op.effect)}}
	return p, nil
}

func (op *lifecycle) ApplyStep(ctx context.Context, p changePlan, _ int) (string, error) {
	node, id := p.Node, strconv.FormatInt(p.VMID, 10)
	api := nodes.New(op.client)
	var raw *json.RawMessage
	var err error
	var kind string
	switch op.action {
	case "lxc_power.start":
		return op.start(ctx, node, id)
	case "lxc_power.shutdown":
		kind = "vzshutdown"
		raw, err = api.CreateLxcStatusShutdown(ctx, node, id, nil)
	case "lxc_power.stop":
		kind = "vzstop"
		raw, err = api.CreateLxcStatusStop(ctx, node, id, nil)
	case "lxc_power.restart":
		kind = "vzreboot"
		raw, err = api.CreateLxcStatusReboot(ctx, node, id, nil)
	case "lxc_delete":
		kind = "vzdestroy"
		raw, err = api.DeleteLxc(ctx, node, id, nil)
	default:
		return "", errors.New("unexpected lifecycle action")
	}
	return op.taskResponse(node, kind, id, raw, err)
}

func (op *lifecycle) VerifyStep(ctx context.Context, p changePlan, _ int, out *writeResult) error {
	if op.action == "lxc_delete" {
		_, err := op.freeID(ctx, &p.VMID)
		out.Removed = err == nil
		return err
	}
	a := existingArgs{ID: &p.VMID}
	a.Node = p.Node
	c, err := a.resolve(ctx, op.target)
	if err != nil || c.Pool != p.Pool || c.template {
		return errors.New("cannot verify guest")
	}
	if err := c.refresh(ctx, op.client, nil); err != nil {
		return err
	}
	if c.Name != op.hostname || c.uid != p.UID {
		return errors.New("guest identity changed")
	}
	out.Power = c.Status
	if c.Status != op.after {
		return errors.New("unexpected power state")
	}
	return nil
}

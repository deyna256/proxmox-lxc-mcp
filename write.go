package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Plan must only read. Apply must submit exactly the checked plan and pass
// its digest to Proxmox for conditional operations. Never retry a lost write.
type mutation interface {
	Plan(context.Context) (changePlan, error)
	Apply(context.Context, changePlan) (taskID string, err error)
}

type writeGate struct {
	cfg       *config
	audit     io.Writer
	approvals approvals
}

type writeResult struct {
	Status   string `json:"status"`
	Steps    []step `json:"steps,omitempty"`
	Approval bool   `json:"approval_required,omitempty"`
	TaskID   string `json:"task_id,omitempty"`
}

func auditOutput(destination string) (io.Writer, func(), error) {
	if destination == "" || destination == "stderr" {
		return os.Stderr, func() {}, nil
	}
	f, err := os.OpenFile(destination, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, nil, errors.New("cannot open audit destination")
	}
	return f, func() { f.Close() }, nil
}

func (g *writeGate) record(name string, p changePlan, decision, task string) error {
	actions := []string{}
	for _, s := range p.Steps {
		if _, ok := writes[s.Action]; ok {
			actions = append(actions, s.Action)
		}
	}
	event := map[string]any{"time": time.Now().UTC(), "caller": "stdio", "connection": name, "node": p.Node, "vmid": p.VMID, "actions": actions, "decision": decision}
	if task != "" {
		event["task_id"] = task
	}
	if err := json.NewEncoder(g.audit).Encode(event); err != nil {
		return errors.New("cannot record audit event")
	}
	return nil
}

func (t target) write(ctx context.Context, req *mcp.CallToolRequest, op mutation, preview bool) (input *mcp.CallToolResult, result writeResult, err error) {
	g := t.gate
	var plan changePlan
	decision := "denied"
	defer func() {
		if auditErr := g.record(t.name, plan, decision, result.TaskID); auditErr != nil {
			err = errors.Join(err, auditErr)
		}
	}()
	if g.cfg.Mode == "readonly" {
		if req != nil {
			plan.Steps = []step{{Action: req.Params.Name}}
		}
		return nil, result, errors.New("readonly mode forbids changes and previews")
	}
	plan, err = op.Plan(ctx)
	if err != nil {
		return nil, result, errors.New("cannot establish change plan")
	}
	required, err := g.cfg.authorize(t.policy, plan)
	if err != nil {
		return nil, result, err
	}
	if preview {
		decision = "preview"
		return nil, writeResult{Status: "preview", Steps: plan.Steps, Approval: required}, nil
	}
	fingerprint := snapshot(req, t.name, plan)
	if required {
		input, err = g.approvals.confirm(ctx, req, t.name, plan, fingerprint)
		if err != nil {
			return nil, result, err
		}
		if input != nil {
			decision = "approval_requested"
			return input, result, nil
		}
	} else if req != nil && (req.Params.RequestState != "" || len(req.Params.InputResponses) > 0) {
		return nil, result, errors.New("unexpected approval response")
	}
	fresh, err := op.Plan(ctx)
	if err != nil || snapshot(req, t.name, fresh) != fingerprint {
		return nil, result, errors.New("plan changed, request a new preview")
	}
	again, err := g.cfg.authorize(t.policy, fresh)
	if err != nil || again != required {
		return nil, result, errors.New("authorization changed")
	}
	if err := ctx.Err(); err != nil {
		return nil, result, err
	}
	if err := g.record(t.name, plan, "authorized", ""); err != nil {
		return nil, result, err
	}
	task, err := op.Apply(ctx, fresh)
	if err != nil {
		decision = "unknown"
		return nil, writeResult{Status: decision, TaskID: task}, errors.New("write outcome unknown, inspect state before retrying")
	}
	decision = "completed"
	if task != "" {
		decision = "running"
	}
	return nil, writeResult{Status: decision, TaskID: task}, nil
}

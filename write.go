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
	Warnings []string `json:"warnings,omitempty"`
	Status   string   `json:"status"`
	Steps    []step   `json:"steps,omitempty"`
	Approval bool     `json:"approval_required,omitempty"`
	TaskID   string   `json:"task_id,omitempty"`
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
	names := []string{}
	for _, s := range p.Steps {
		if _, ok := actions[s.Action]; ok {
			names = append(names, s.Action)
		}
	}
	event := map[string]any{"time": time.Now().UTC(), "caller": "stdio", "connection": name, "node": p.Node, "vmid": p.VMID, "actions": names, "decision": decision}
	if task != "" {
		event["task_id"] = task
	}
	if err := json.NewEncoder(g.audit).Encode(event); err != nil {
		return errors.New("cannot record audit event")
	}
	return nil
}

type checkedPlan struct {
	plan        changePlan
	required    bool
	fingerprint [32]byte
}

func (t target) prepare(ctx context.Context, req *mcp.CallToolRequest, op mutation) (checkedPlan, error) {
	plan, err := op.Plan(ctx)
	if err != nil {
		return checkedPlan{}, errors.New("cannot establish change plan")
	}
	checked := checkedPlan{plan: plan}
	checked.required, err = t.gate.cfg.authorize(t.name, plan)
	if err != nil {
		return checked, err
	}
	checked.fingerprint, err = snapshot(req, t.name, plan)
	return checked, err
}

func (t target) write(ctx context.Context, req *mcp.CallToolRequest, op mutation, preview bool) (*mcp.CallToolResult, writeResult, error) {
	g := t.gate
	deny := func(plan changePlan, err error) (*mcp.CallToolResult, writeResult, error) {
		return nil, writeResult{}, errors.Join(err, g.record(t.name, plan, "denied", ""))
	}
	if g.cfg.Mode == "readonly" {
		var plan changePlan
		if req != nil {
			plan.Steps = []step{{Action: req.Params.Name}}
		}
		return deny(plan, errors.New("readonly mode forbids changes and previews"))
	}
	checked, err := t.prepare(ctx, req, op)
	plan := checked.plan
	if err != nil {
		return deny(plan, err)
	}
	if preview {
		result := writeResult{Status: "preview", Steps: plan.Steps, Approval: checked.required}
		return nil, result, g.record(t.name, plan, "preview", "")
	}
	if checked.required {
		input, err := g.approvals.confirm(ctx, req, t.name, plan, checked.fingerprint)
		if err != nil {
			return deny(plan, err)
		}
		if input != nil {
			return input, writeResult{}, g.record(t.name, plan, "approval_requested", "")
		}
	} else if req != nil && (req.Params.RequestState != "" || len(req.Params.InputResponses) > 0) {
		return deny(plan, errors.New("unexpected approval response"))
	}
	fresh, err := t.prepare(ctx, req, op)
	if err != nil {
		return deny(plan, err)
	}
	if fresh.fingerprint != checked.fingerprint || fresh.required != checked.required {
		return deny(plan, errors.New("plan or authorization changed, request a new preview"))
	}
	if err := g.record(t.name, fresh.plan, "authorized", ""); err != nil {
		return nil, writeResult{}, err
	}
	// Audit I/O may block. Recheck the live policy and cancellation at submission.
	required, err := g.cfg.authorize(t.name, fresh.plan)
	if err != nil || required != fresh.required {
		return deny(fresh.plan, errors.New("authorization changed"))
	}
	if err := ctx.Err(); err != nil {
		return deny(fresh.plan, err)
	}
	return t.submit(ctx, op, fresh.plan)
}

func (t target) submit(ctx context.Context, op mutation, plan changePlan) (*mcp.CallToolResult, writeResult, error) {
	task, err := op.Apply(ctx, plan)
	result := writeResult{TaskID: task, Status: "completed"}
	if task != "" {
		result.Status = "running"
	}
	if err != nil {
		result.Status = "unknown"
		result.Warnings = []string{"Write outcome unknown. Inspect state before retrying."}
	}
	// Once submitted, a logging failure must never obscure the task reference.
	if auditErr := t.gate.record(t.name, plan, result.Status, task); auditErr != nil {
		result.Warnings = append(result.Warnings, auditErr.Error())
	}
	if err == nil {
		return nil, result, nil
	}
	// The MCP SDK discards typed output on Go errors. Preserve recovery
	// information for clients even when the adapter reports an uncertain outcome.
	body, marshalErr := json.Marshal(result)
	if marshalErr != nil {
		return nil, result, marshalErr
	}
	return &mcp.CallToolResult{IsError: true, StructuredContent: result, Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}, result, nil
}

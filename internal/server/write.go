package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"time"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A successful asynchronous submission may have no task reference. Only
// retry inventory reads while the adapter still expects a state change.
var errAwaitInventory = errors.New("waiting for inventory")

// Plan must only read and return client-safe errors. ApplyStep must submit only the indexed step and pass
// its digest to Proxmox for conditional operations. Never retry a lost write.
type mutation interface {
	Plan(context.Context) (policy.Plan, error)
	ApplyStep(context.Context, policy.Plan, int) (taskID string, err error)
	VerifyStep(context.Context, policy.Plan, int, *writeResult) error
}

type writeGate struct {
	cfg       *config
	audit     io.Writer
	approvals approvals
	tasks     taskHistory
}

type writeOptions struct {
	DryRun  bool  `json:"dry_run,omitempty"`
	Wait    *bool `json:"wait,omitempty"`
	Timeout *int  `json:"timeout,omitempty"`
}

type writeResult struct {
	TargetNode      string            `json:"target_node,omitempty"`
	ObservedNode    string            `json:"observed_node,omitempty"`
	Image           string            `json:"image,omitempty"`
	Networks        *[]network        `json:"networks,omitempty"`
	PendingNetworks []network         `json:"pending_networks,omitempty"`
	PendingRemovals []string          `json:"pending_network_removals,omitempty"`
	PendingDisks    []volume          `json:"pending_disks,omitempty"`
	Previous        string            `json:"previous_state,omitempty"`
	Power           string            `json:"observed_state,omitempty"`
	Removed         bool              `json:"removed,omitempty"`
	Disks           []volume          `json:"disks,omitempty"`
	Restart         *bool             `json:"restart_required,omitempty"`
	Observed        *containerDetails `json:"observed,omitempty"`
	Connection      string            `json:"connection"`
	Node            string            `json:"node"`
	ID              int64             `json:"id,omitempty"`
	RemainingSteps  []string          `json:"remaining_steps,omitempty"`
	Code            string            `json:"code,omitempty"`
	Message         string            `json:"message,omitempty"`
	Warnings        []string          `json:"warnings,omitempty"`
	Status          string            `json:"status"`
	Steps           []policy.Step     `json:"steps,omitempty"`
	Approval        bool              `json:"approval_required,omitempty"`
	TaskID          string            `json:"task_id,omitempty"`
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

var errAudit = errors.New("cannot record audit event")

func (g *writeGate) record(name string, p policy.Plan, number int, decision, task string) error {
	names := []string{}
	for _, s := range p.Steps {
		if policy.Known(s.Action) {
			names = append(names, s.Action)
		}
	}
	event := map[string]any{"time": time.Now().UTC(), "caller": cmp.Or(g.cfg.caller, "stdio"), "connection": name, "node": p.Node, "actions": names, "decision": decision}
	if number > 0 {
		event["step"] = number
		event["action"] = p.Steps[number-1].Action
	}
	if p.VMID > 0 {
		event["vmid"] = p.VMID
	}
	if p.Destination != "" {
		event["target_node"] = p.Destination
	}
	if p.Image != "" {
		event["image"] = p.Image
	}
	if task != "" {
		event["task_id"] = task
	}
	if err := json.NewEncoder(g.audit).Encode(event); err != nil {
		return errAudit
	}
	return nil
}

type checkedPlan struct {
	plan        policy.Plan
	required    bool
	fingerprint [32]byte
}

func (t target) prepare(ctx context.Context, req *mcp.CallToolRequest, op mutation) (checkedPlan, error) {
	plan, err := op.Plan(ctx)
	if err != nil {
		return checkedPlan{}, err
	}
	checked := checkedPlan{plan: plan}
	checked.required, err = t.gate.cfg.authorize(t.name, plan)
	if err != nil {
		return checked, err
	}
	checked.fingerprint, err = snapshot(req, t.name, plan)
	return checked, err
}

func (t target) write(ctx context.Context, req *mcp.CallToolRequest, op mutation, opts writeOptions) (*mcp.CallToolResult, writeResult, error) {
	timeout, err := opts.duration()
	if err != nil {
		return nil, writeResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	g := t.gate
	deny := func(plan policy.Plan, err error) (*mcp.CallToolResult, writeResult, error) {
		if len(plan.Steps) == 0 && req != nil && req.Params != nil && policy.Known(req.Params.Name) {
			plan.Steps = []policy.Step{{Action: req.Params.Name}}
		}
		return nil, writeResult{}, errors.Join(err, g.record(t.name, plan, 0, "denied", ""))
	}
	if !policy.Writable(g.cfg.Mode) {
		return deny(policy.Plan{}, errors.New("readonly mode forbids changes and previews"))
	}
	checked, err := t.prepare(ctx, req, op)
	plan := checked.plan
	if err != nil {
		return deny(plan, err)
	}
	if opts.DryRun {
		result := planResult(plan, t.name)
		result.Status, result.Approval = "preview", checked.required
		return nil, result, g.record(t.name, plan, 0, "preview", "")
	}
	if checked.required {
		input, err := g.approvals.confirm(ctx, req, t.name, plan, checked.fingerprint)
		if err != nil {
			return deny(plan, err)
		}
		if input != nil {
			return input, writeResult{}, g.record(t.name, plan, 0, "approval_requested", "")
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
	return t.submit(ctx, op, fresh, opts.Wait == nil || *opts.Wait)
}

func planResult(p policy.Plan, connection string) writeResult {
	return writeResult{
		Connection: connection, Node: p.Node, TargetNode: p.Destination, ID: p.VMID,
		Image: p.Image, Previous: p.Previous, Steps: p.Steps,
	}
}

// Recheck policy after potentially blocking audit I/O and before each step.
func (t target) beforeStep(ctx context.Context, checked checkedPlan, number int) error {
	if err := t.gate.record(t.name, checked.plan, number, "authorized", ""); err != nil {
		return err
	}
	required, err := t.gate.cfg.authorize(t.name, checked.plan)
	if err != nil || required != checked.required {
		return errors.New("authorization changed")
	}
	return ctx.Err()
}

func (t target) submit(ctx context.Context, op mutation, checked checkedPlan, wait bool) (*mcp.CallToolResult, writeResult, error) {
	plan := checked.plan
	out := planResult(plan, t.name)
	for _, s := range plan.Steps {
		out.RemainingSteps = append(out.RemainingSteps, s.Action)
	}
	for i := range plan.Steps {
		if err := t.beforeStep(ctx, checked, i+1); err != nil {
			if i == 0 {
				return nil, writeResult{}, errors.Join(err, t.gate.record(t.name, plan, i+1, "denied", ""))
			}
			if auditErr := t.gate.record(t.name, plan, i+1, "partial", ""); auditErr != nil || errors.Is(err, errAudit) {
				out.Warnings = append(out.Warnings, errAudit.Error())
			}
			out.Status, out.Code, out.Message = "partial", "step_not_started", "Check policy and current state before requesting remaining steps."
			return toolFailure(out)
		}
		out.RemainingSteps = out.RemainingSteps[1:]
		task, err := op.ApplyStep(pve.WithRetries(ctx, 0), plan, i)
		out.TaskID = task
		out.Status = "completed"
		if errors.Is(err, errAwaitInventory) {
			out.Status = "running"
		} else if err != nil {
			out.Status, out.Code, out.Message = "unknown", "submission_unknown", "Inspect state before retrying the write."
		} else if task != "" {
			if t.gate.cfg.caller != "" {
				t.gate.tasks.add(t.name, task)
			}
			out.Status = "running"
		}
		// Persist the reference before waiting, even if the caller disconnects.
		record := func() {
			if err := t.gate.record(t.name, plan, i+1, out.Status, task); err != nil {
				out.Warnings = append(out.Warnings, err.Error())
			}
		}
		if out.Status == "running" {
			record()
		}
		if wait && out.Status == "running" && task == "" {
			if err := awaitInventory(ctx, op, plan, i, &out); err != nil {
				out.Status, out.Code, out.Message = "unknown", "verification_pending", "Inspect inventory before retrying. Proxmox returned no task ID."
				record()
				return toolFailure(out)
			}
			out.Status = "completed"
			record()
			continue
		}
		if wait && out.Status == "running" {
			result := t.waitTask(ctx, plan.Node, task)
			out.Status, out.Code, out.Message = result.Status, result.Code, result.Message
			if result.Status == "completed" && result.ExitStatus != "OK" {
				out.Warnings = append(out.Warnings, plan.Steps[i].Action+": "+result.ExitStatus)
			}
		}
		switch out.Status {
		case "running":
			if task == "" {
				out.Message = "No task ID returned. Check the target in inventory before proceeding."
			}
			return nil, out, nil
		case "completed":
			if err := awaitInventory(ctx, op, plan, i, &out); err != nil {
				out.Status, out.Code, out.Message = "partial", "verification_failed", "Could not verify the completed step. Inspect the resource before continuing."
				record()
				return toolFailure(out)
			}
			record()
			continue
		default:
			if i > 0 {
				out.Status = "partial"
			}
			record()
			return toolFailure(out)
		}
	}
	return nil, out, nil
}

func awaitInventory(ctx context.Context, op mutation, p policy.Plan, i int, out *writeResult) error {
	// A completed task can precede the cluster inventory refresh.
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := op.VerifyStep(ctx, p, i, out)
		if !errors.Is(err, errAwaitInventory) || out.TaskID != "" && time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func (opts writeOptions) duration() (time.Duration, error) {
	if opts.Timeout == nil {
		return defaultTimeout, nil
	}
	if *opts.Timeout < 1 || *opts.Timeout > 3600 {
		return 0, errors.New("timeout must be between 1 and 3600 seconds")
	}
	return time.Duration(*opts.Timeout) * time.Second, nil
}

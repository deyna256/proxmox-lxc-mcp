package server

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/api/nodes"
	pve "github.com/fivetwenty-io/proxmox-apiclient-go/v3/pkg/client"
)

const defaultTimeout = 30 * time.Second

type taskArgs struct {
	Connection string `json:"connection,omitempty"`
	Node       string `json:"node" jsonschema:"Node returned with the task."`
	TaskID     string `json:"task_id" jsonschema:"Complete native Proxmox UPID."`
}

func (a taskArgs) connectionName() string { return a.Connection }

type taskResult struct {
	Status     string `json:"status"`
	Connection string `json:"connection"`
	Node       string `json:"node"`
	TaskID     string `json:"task_id"`
	State      string `json:"state"`
	ExitStatus string `json:"exit_status,omitempty"`
	Code       string `json:"code,omitempty"`
	Message    string `json:"message,omitempty"`
}

func (r taskResult) failed() bool { return r.Status == "failed" || r.Status == "unknown" }

var taskPattern = regexp.MustCompile(`^UPID:([A-Za-z0-9][A-Za-z0-9-]*):[[:xdigit:]]{8}:[[:xdigit:]]{8,9}:[[:xdigit:]]{8}:([A-Za-z0-9_-]+):([^:/[:space:]]*):([^:/[:space:]]+):$`)
var taskWarnings = regexp.MustCompile(`^WARNINGS: [0-9]+$`)
var errTaskUnavailable = errors.New("task unavailable, check the connection, node and task ID")

type taskRef struct{ node, upid, kind, id, user string }

func (t target) taskRef(node, upid string) (taskRef, error) {
	c, err := t.gate.cfg.connection(t.name)
	parts := taskPattern.FindStringSubmatch(upid)
	owner, _, _ := strings.Cut(c.Token, "=")
	if err != nil || !c.Nodes.Allows(node) || parts == nil || parts[1] != node || parts[4] != owner {
		return taskRef{}, errTaskUnavailable
	}
	user, _, _ := strings.Cut(owner, "!")
	return taskRef{node, upid, parts[2], parts[3], user}, nil
}

// Do not rely on Sys.Audit alone, which may expose
// other operators' tasks. A pool restriction also requires a visible guest.
func getTask(ctx context.Context, t target, a taskArgs) (taskResult, error) {
	if t.gate.cfg.caller != "" && !t.gate.tasks.contains(t.name, a.TaskID) {
		return taskResult{}, errTaskUnavailable
	}
	ref, err := t.taskRef(a.Node, a.TaskID)
	if err != nil {
		return taskResult{}, err
	}
	c := t.gate.cfg.Connections[t.name]
	// Appliance downloads belong to the node, not to a guest pool.
	if ref.kind == "download" && imageName.MatchString(ref.id) {
		if c.Storages.DeniesAll() {
			return taskResult{}, errTaskUnavailable
		}
		return t.readTask(ctx, ref)
	}
	owner, node := ref.id, a.Node
	if ref.kind == "imgdel" {
		var store string
		if !strings.Contains(ref.id, "@") {
			if !storageName.MatchString(ref.id) || !c.Storages.Allows(ref.id) {
				return taskResult{}, errTaskUnavailable
			}
			return t.readTask(ctx, ref)
		}
		owner, store, _ = strings.Cut(ref.id, "@")
		if !storageName.MatchString(store) || !c.Storages.Allows(store) {
			return taskResult{}, errTaskUnavailable
		}
		// Shared archives can be removed from a different node.
		node = ""
	}
	// Migration tasks stay on the source after the guest moves.
	if ref.kind == "vzmigrate" {
		node = ""
	}
	if c.Pools != nil || node == "" && c.Nodes != nil {
		id, err := strconv.ParseInt(owner, 10, 64)
		if err != nil || id <= 0 || !strings.HasPrefix(ref.kind, "vz") && ref.kind != "resize" && ref.kind != "move_volume" && ref.kind != "imgdel" {
			return taskResult{}, errTaskUnavailable
		}
		lookup := getArgs{ID: &id}
		lookup.Node = node
		if _, err := lookup.resolve(ctx, t); err != nil {
			return taskResult{}, errTaskUnavailable
		}
	}
	return t.readTask(ctx, ref)
}

func (t target) readTask(ctx context.Context, ref taskRef) (taskResult, error) {
	data, err := nodes.New(t.client).ListTasksStatus(pve.WithRetries(ctx, 0), ref.node, ref.upid)
	// PVE splits the token owner into user and tokenid. The full UPID retains both.
	if err != nil || data.Upid != ref.upid || data.Node != ref.node || data.Type != ref.kind || data.Id != ref.id || data.User != ref.user {
		return taskResult{}, errTaskUnavailable
	}
	result := taskResult{Connection: t.name, Node: ref.node, TaskID: ref.upid, State: data.Status}
	switch data.Status {
	case "running":
		result.Status = "running"
	case "stopped":
		switch {
		case data.Exitstatus == nil || *data.Exitstatus == "" || *data.Exitstatus == "unexpected status":
			result.Status = "unknown"
			result.Code = "missing_exit_status"
			result.Message = "No reliable exit status was reported. Inspect the resource before retrying."
		case *data.Exitstatus == "OK" || taskWarnings.MatchString(*data.Exitstatus):
			result.Status = "completed"
			result.ExitStatus = *data.Exitstatus
		default:
			result.Status = "failed"
			result.ExitStatus = "error"
			result.Code = "task_failed"
			result.Message = "Proxmox reported a failure. Inspect the task in Proxmox before retrying."
		}
	default:
		return taskResult{}, errTaskUnavailable
	}
	return result, nil
}

func (t target) waitTask(ctx context.Context, node, upid string) taskResult {
	ref, err := t.taskRef(node, upid)
	if err != nil {
		return taskResult{Status: "unknown", Code: "invalid_task", Message: "Inspect the submitted operation in Proxmox."}
	}
	for ctx.Err() == nil {
		result, err := t.readTask(ctx, ref)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return taskResult{Status: "unknown", Code: "task_unavailable", Message: "Check task_get and inspect state before retrying."}
		}
		if result.Status != "running" {
			return result
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
	return taskResult{Status: "running"}
}

// A shared Proxmox token cannot distinguish HTTP callers. Remember only
// recent submissions for each caller, across that caller's MCP sessions.
type taskKey struct{ connection, upid string }
type taskHistory struct {
	mu     sync.Mutex
	recent []taskKey
	next   int
}

func (h *taskHistory) add(connection, upid string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	const capacity = 1024
	key := taskKey{connection, upid}
	if len(h.recent) < capacity {
		h.recent = append(h.recent, key)
		return
	}
	h.recent[h.next] = key
	h.next = (h.next + 1) % capacity
}
func (h *taskHistory) contains(connection, upid string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.recent, taskKey{connection, upid})
}

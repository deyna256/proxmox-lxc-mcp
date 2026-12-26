package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const sampleTask = "UPID:a:00000001:00000002:67000000:vzstart:220:test@pve!id:"

func taskFixture(t *testing.T, status func(http.ResponseWriter, *http.Request)) config {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected method %s", r.Method)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api2/json/cluster/resources":
			fmt.Fprint(w, `{"data":[{"type":"lxc","vmid":220,"node":"a","pool":"lab","status":"running"}]}`)
		case "/api2/json/nodes/a/tasks/" + sampleTask + "/status":
			status(w, r)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	c := testConnection(t, srv, policy.Scope{Nodes: policy.Allowlist{"a"}, Pools: policy.Allowlist{"lab"}})
	return config{Mode: "full", Connections: map[string]connection{"lab": c}}
}

func sendTask(w http.ResponseWriter, state, exit string) {
	fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":"220","type":"vzstart","user":"test@pve","tokenid":"id","status":%q,"exitstatus":%q}}`, sampleTask, state, exit)
}

func TestTask(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	for _, tc := range []struct{ name, state, exit, want string }{
		{"warnings", "stopped", "WARNINGS: 2", "completed"},
		{"unexpected", "stopped", "unexpected status", "unknown"},
		{"pending", "running", "", "running"},
		{"done", "stopped", "OK", "completed"},
		{"failed", "stopped", "secret details", "failed"},
		{"unknown", "stopped", "", "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := connect(t, taskFixture(t, func(w http.ResponseWriter, _ *http.Request) { sendTask(w, tc.state, tc.exit) }))
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "task_get", Arguments: map[string]string{"node": "a", "task_id": sampleTask}})
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(result.StructuredContent)
			var out map[string]any
			if err != nil || json.Unmarshal(raw, &out) != nil || out["status"] != tc.want || out["task_id"] != sampleTask || out["connection"] != "lab" || out["node"] != "a" || result.IsError != (tc.want == "unknown" || tc.want == "failed") {
				t.Fatalf("unexpected result %s", raw)
			}
			wantCode := map[string]string{"failed": "task_failed", "unknown": "missing_exit_status"}[tc.want]
			if code, _ := out["code"].(string); code != wantCode {
				t.Fatalf("code = %q, want %q", code, wantCode)
			}
			if err := client.outputs["task_get"].Validate(out); err != nil {
				t.Fatal(err)
			}
			all, _ := json.Marshal(result)
			if strings.Contains(string(all), "secret") {
				t.Fatalf("leaked upstream details %s", all)
			}
		})
	}
	t.Run("access", func(t *testing.T) {
		var calls atomic.Int32
		cfg := taskFixture(t, func(w http.ResponseWriter, _ *http.Request) { calls.Add(1); http.Error(w, "secret", 403) })
		client := connect(t, cfg)
		for _, args := range []map[string]string{
			{"node": "b", "task_id": sampleTask},
			{"node": "a", "task_id": "bad"},
			{"node": "a", "task_id": strings.Replace(sampleTask, "!id", "!other", 1)},
			{"node": "a", "task_id": sampleTask, "connection": "other"},
			{"node": "a", "task_id": sampleTask},
		} {
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "task_get", Arguments: args})
			if err != nil || !result.IsError {
				t.Fatalf("expected denial: %v %v", result, err)
			}
		}
		c := cfg.Connections["lab"]
		c.Pools = policy.Allowlist{"other"}
		cfg.Connections["lab"] = c
		result, err := connect(t, cfg).CallTool(t.Context(), &mcp.CallToolParams{Name: "task_get", Arguments: map[string]string{"node": "a", "task_id": sampleTask}})
		if err != nil || !result.IsError || calls.Load() != 1 {
			t.Fatalf("access checks failed: %v requests=%d", err, calls.Load())
		}
	})
}

func TestTaskWait(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	for _, tc := range []struct {
		name          string
		options       writeOptions
		want, code    string
		writes, polls int
	}{
		{"no wait", writeOptions{Wait: new(false)}, "running", "", 1, 0},
		{"success", writeOptions{}, "completed", "", 2, 3},
		{"disconnect", writeOptions{}, "unknown", "task_unavailable", 1, 1},
		{"failure", writeOptions{}, "failed", "task_failed", 1, 1},
		{"partial", writeOptions{}, "partial", "task_failed", 2, 2},
		{"timeout", writeOptions{Timeout: new(1)}, "running", "", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			cfg := taskFixture(t, func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				switch {
				case tc.name == "disconnect":
					panic(http.ErrAbortHandler)
				case tc.name == "failure" || tc.name == "partial" && n == 2:
					sendTask(w, "stopped", "secret")
				case tc.name == "timeout":
					<-r.Context().Done()
				case tc.name == "success" && n == 1:
					sendTask(w, "running", "")
				default:
					sendTask(w, "stopped", "OK")
				}
			})
			client, err := openClient(cfg.Connections["lab"])
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			dst := target{name: "lab", client: client, gate: &writeGate{cfg: &cfg, audit: io.Discard}}
			op := exampleChange()
			op.plan.Steps = append(op.plan.Steps, policy.Step{Action: "lxc_power.start", Effect: "start"})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			res, out, err := dst.write(ctx, nil, op, tc.options)
			if err != nil || ctx.Err() != nil {
				t.Fatalf("write: %v, parent: %v", err, ctx.Err())
			}
			wantError := tc.want != "completed" && tc.want != "running"
			if out.Status != tc.want || out.Code != tc.code || (res != nil && res.IsError) != wantError {
				t.Fatalf("unexpected result %+v", out)
			}
			if out.TaskID != sampleTask || out.Connection != "lab" || out.Node != "a" || out.ID != 220 {
				t.Fatalf("missing task reference %+v", out)
			}
			var remaining []string
			if tc.writes == 1 {
				remaining = []string{"lxc_power.start"}
			}
			if op.writes != tc.writes || int(calls.Load()) != tc.polls || !slices.Equal(out.RemainingSteps, remaining) {
				t.Fatalf("got %+v err=%v writes=%d polls=%d", out, err, op.writes, calls.Load())
			}
		})
	}
}

func TestInvalidSubmittedTask(t *testing.T) {
	cfg := config{Connections: map[string]connection{"lab": {Token: "test@pve!id=fixture"}}}
	dst := target{name: "lab", gate: &writeGate{cfg: &cfg}}
	got := dst.waitTask(t.Context(), "a", "invalid")
	if got.Status != "unknown" || got.Code != "invalid_task" {
		t.Fatalf("unexpected result %+v", got)
	}
}

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLifecycle(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	for _, tc := range []struct{ name, action, before, after, kind, status string }{
		{"start", "start", "stopped", "running", "vzstart", "completed"},
		{"shutdown", "shutdown", "running", "stopped", "vzshutdown", "completed"},
		{"stop", "stop", "running", "stopped", "vzstop", "completed"},
		{"restart", "restart", "running", "running", "vzreboot", "completed"},
		{"timeout", "shutdown", "running", "running", "vzshutdown", "running"},
		{"unchanged", "stop", "running", "running", "vzstop", "partial"},
		{"remove", "", "stopped", "", "vzdestroy", "completed"},
		{"still allocated", "", "stopped", "", "vzdestroy", "partial"},
		{"running", "", "running", "", "", ""},
		{"protected", "", "stopped", "", "", ""},
		{"configured", "", "stopped", "", "", ""},
		{"denied", "", "stopped", "", "", ""},
		{"disabled", "stop", "running", "", "", ""},
		{"preview", "shutdown", "running", "", "", "preview"},
		{"invalid", "delete", "stopped", "", "", ""},
		{"pending protection", "", "stopped", "", "", ""},
		{"unused", "", "stopped", "", "", ""},
		{"pending unused", "", "stopped", "", "", ""},
		{"allowed unused", "", "stopped", "", "vzdestroy", "completed"},
		{"changed after approval", "", "stopped", "", "", ""},
		{"replacement", "start", "stopped", "", "vzstart", "partial"},
		{"unknown HA", "shutdown", "running", "", "", ""},
		{"HA", "shutdown", "running", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, prompts atomic.Int32
			task := "UPID:a:00000001:00000002:67000000:" + tc.kind + ":220:test@pve!id:"
			const base = "/nodes/a/lxc/220"
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path := strings.TrimPrefix(r.URL.Path, "/api2/json")
				if r.Method != "GET" {
					writes.Add(1)
					want := "POST " + base + "/status/" + tc.action
					if tc.action == "restart" {
						want = "POST " + base + "/status/reboot"
					}
					if tc.action == "" {
						want = "DELETE " + base
					}
					if r.Method+" "+path != want || r.ParseForm() != nil || len(r.Form) > 0 {
						t.Errorf("unexpected write: %s %s %v", r.Method, path, r.Form)
					}
					fmt.Fprintf(w, `{"data":%q}`, task)
					return
				}
				state := tc.before
				if writes.Load() > 0 {
					state = tc.after
				}
				switch path {
				case "/cluster/resources":
					fmt.Fprint(w, `{"data":[{"type":"lxc","vmid":220,"name":"demo","node":"a","pool":"lab","status":"stopped"}]}`)
				case base + "/config":
					pending := r.URL.Query().Get("current") == ""
					protected := tc.name == "protected" || tc.name == "pending protection" && pending
					extra := ""
					if tc.name == "unused" || tc.name == "pending unused" && pending {
						extra = `,"unused0":"private:old"`
					}
					if tc.name == "allowed unused" {
						extra = `,"unused0":"ssd:old"`
					}
					fmt.Fprintf(w, `{"data":{"digest":"abc","hostname":"demo","cores":2,"unprivileged":1,"rootfs":"ssd:vol,size=8G","protection":%t%s}}`, protected, extra)
				case base + "/status/current":
					uid := "original"
					if tc.name == "changed after approval" && prompts.Load() > 0 || tc.name == "replacement" && writes.Load() > 0 {
						uid = "replacement"
					}
					ha := fmt.Sprintf(`{"managed":%t}`, tc.name == "HA")
					if tc.name == "unknown HA" {
						ha = "{}"
					}
					fmt.Fprintf(w, `{"data":{"vmid":220,"uid":%q,"name":"demo","status":%q,"ha":%s}}`, uid, state, ha)
				case "/nodes/a/tasks/" + task + "/status":
					status := "stopped"
					if tc.name == "timeout" {
						status = "running"
					}
					fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":"220","type":%q,"user":"test@pve","status":%q,"exitstatus":"OK"}}`, task, tc.kind, status)
				case "/cluster/nextid":
					if r.URL.Query().Get("vmid") != "220" || writes.Load() != 1 {
						t.Error("wrong removal check")
					}
					if tc.name == "still allocated" {
						w.WriteHeader(400)
						return
					}
					fmt.Fprint(w, `{"data":"220"}`)
				default:
					t.Errorf("unexpected GET %s", path)
					w.WriteHeader(400)
				}
			}))
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Storages: policy.Allowlist{"ssd"}})
			if tc.name == "configured" {
				c.Protected = []int64{220}
			}
			cfg := config{Connections: map[string]connection{"lab": c}, Mode: "full"}
			if tc.name == "denied" || tc.name == "preview" || tc.name == "changed after approval" {
				cfg.Mode = "safe"
			}
			if tc.name == "disabled" {
				cfg.DisabledTools = []string{"lxc_power.stop"}
			}
			server, closeServer, err := newServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(closeServer)
			session := testSession(t, server, &mcp.ClientOptions{ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				prompts.Add(1)
				if tc.name == "changed after approval" {
					return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
				}
				return &mcp.ElicitResult{Action: "decline"}, nil
			}}, nil)
			args := map[string]any{"name": "demo"}
			tool := "lxc_delete"
			if tc.action != "" {
				tool = "lxc_power"
				args["action"] = tc.action
			}
			if tc.name == "timeout" {
				args["timeout"] = 1
			}
			if tc.name == "preview" {
				args["dry_run"] = true
			}
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			var out struct {
				Status   string
				ID       int64
				Previous string `json:"previous_state"`
				Observed string `json:"observed_state"`
				Removed  bool
				Task     string `json:"task_id"`
				Approval bool   `json:"approval_required"`
			}
			raw, _ := json.Marshal(result.StructuredContent)
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
			var expected int32
			if tc.kind != "" {
				expected = 1
			}
			var expectedPrompts int32
			if tc.name == "denied" || tc.name == "changed after approval" {
				expectedPrompts = 1
			}
			if writes.Load() != expected || out.Status != tc.status || result.IsError != (tc.status == "" || tc.status == "partial") || prompts.Load() != expectedPrompts {
				t.Fatalf("writes=%d prompts=%d result=%+v", writes.Load(), prompts.Load(), result)
			}
			if expected == 1 && (out.Task != task || out.ID != 220 || out.Previous != tc.before || out.Removed != (tc.name == "remove" || tc.name == "allowed unused")) {
				t.Fatalf("wrong result %s", raw)
			}
			if tc.action != "" && expected == 1 && tc.status != "running" && out.Observed != tc.after {
				t.Fatalf("wrong state %s", raw)
			}
			if tc.name == "preview" && !out.Approval {
				t.Error("missing approval")
			}
		})
	}
}

func TestPowerDiscovery(t *testing.T) {
	disabled := []string{"lxc_power.shutdown", "lxc_power.stop", "lxc_power.restart"}
	c := connection{URL: testEndpoint(t, "https://pve.example"), Token: "test@pve!id=secret"}
	cfg := config{Mode: "full", DisabledTools: disabled, Connections: map[string]connection{"lab": c}}
	client := connect(t, cfg)
	tools, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name != "lxc_power" {
			continue
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil || !strings.Contains(string(raw), `"enum":["start"]`) || tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint {
			t.Fatalf("unexpected start-only discovery: %s", raw)
		}
	}
	cfg.DisabledTools = append(disabled, "lxc_power.start")
	connect(t, cfg)
}

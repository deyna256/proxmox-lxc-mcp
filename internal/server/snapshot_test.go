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

func TestSnapshot(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	for _, tc := range []struct {
		name, action, snap, status string
		writes, prompts            int32
	}{
		{"page", "list", "", "completed", 0, 0},
		{"empty", "list", "", "completed", 0, 0},
		{"create", "create", "checkpoint", "completed", 1, 0},
		{"unsupported", "create", "checkpoint", "", 0, 0},
		{"duplicate", "create", "base", "", 0, 0},
		{"reserved", "create", "current", "", 0, 0},
		{"invalid", "create", "../bad", "", 0, 0},
		{"missing", "rollback", "absent", "", 0, 0},
		{"dependent", "delete", "base", "", 0, 0},
		{"incomplete", "rollback", "base", "", 0, 0},
		{"running", "rollback", "base", "", 0, 0},
		{"denied bridge", "rollback", "base", "", 0, 0},
		{"denied storage", "delete", "base", "", 0, 0},
		{"limit", "rollback", "base", "", 0, 0},
		{"preview", "rollback", "base", "preview", 0, 0},
		{"cancel", "rollback", "base", "", 0, 1},
		{"decline", "delete", "base", "", 0, 1},
		{"changed", "delete", "base", "", 0, 1},
		{"delete", "delete", "base", "completed", 1, 1},
		{"rollback", "rollback", "base", "completed", 1, 1},
		{"wrong root", "rollback", "base", "partial", 1, 1},
		{"wrong network", "rollback", "base", "partial", 1, 1},
		{"managed", "rollback", "base", "", 0, 0},
		{"retained limit", "rollback", "base", "", 0, 0},
		{"cycle", "list", "", "", 0, 0},
		{"other changed", "create", "checkpoint", "partial", 1, 0},
		{"wrong parent", "delete", "base", "partial", 1, 1},
		{"lost", "rollback", "base", "partial", 1, 1},
		{"not deleted", "delete", "base", "partial", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, prompts atomic.Int32
			srv := snapshotFixture(t, tc.name, &writes, &prompts)
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Bridges: policy.Allowlist{"vmbr0"}, Storages: policy.Allowlist{"ssd"}, Limits: policy.Limits{Memory: 1024}})
			if tc.name == "retained limit" {
				c.Limits.Disk = 10
			}
			cfg := config{Mode: "safe", Connections: map[string]connection{"lab": c}}
			if tc.action == "list" {
				cfg.Mode = "readonly"
			}
			server, closeServer, err := newServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(closeServer)
			session := testSession(t, server, &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				prompts.Add(1)
				if writes.Load() != 0 || !strings.Contains(r.Params.Message, tc.snap) || !strings.Contains(r.Params.Message, "permanent") {
					t.Errorf("incomplete prompt %q", r.Params.Message)
				}
				if tc.name == "decline" || tc.name == "cancel" {
					return &mcp.ElicitResult{Action: tc.name}, nil
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
			}}, nil)
			args := map[string]any{"action": tc.action, "id": 220}
			if tc.snap != "" {
				args["snapshot"] = tc.snap
			}
			if tc.name == "preview" {
				args["dry_run"] = true
			}
			if tc.name == "page" {
				args["limit"] = 1
			}
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_snapshot", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(result.StructuredContent)
			var out struct {
				Status string
				Items  []struct {
					Name, Parent string
					Timestamp    int64
				}
				Next     int  `json:"next_offset"`
				Approval bool `json:"approval_required"`
			}
			if json.Unmarshal(raw, &out) != nil || tc.writes != writes.Load() || tc.prompts != prompts.Load() || out.Status != tc.status || result.IsError != (tc.status == "" || tc.status == "partial") || strings.Contains(string(raw), "private") {
				t.Fatalf("writes=%d prompts=%d result=%s", writes.Load(), prompts.Load(), raw)
			}
			if tc.name == "page" && (len(out.Items) != 1 || out.Items[0].Name != "base" || out.Items[0].Timestamp != 101 || out.Next != 1) {
				t.Fatal(string(raw))
			}
			if tc.name == "empty" && (out.Items == nil || len(out.Items) > 0) {
				t.Fatal(string(raw))
			}
			if tc.name == "preview" && (!out.Approval || !strings.Contains(string(raw), "permanent")) {
				t.Fatal(string(raw))
			}
		})
	}
}

func snapshotFixture(t *testing.T, scenario string, writes, prompts *atomic.Int32) *httptest.Server {
	const base = "/nodes/a/lxc/220"
	const snap = base + "/snapshot"
	kind := "vzrollback"
	method, path := "POST", snap+"/base/rollback"
	switch scenario {
	case "create", "other changed":
		kind, path = "vzsnapshot", snap
	case "delete", "not deleted", "wrong parent":
		kind, method, path = "vzdelsnapshot", "DELETE", snap+"/base"
	}
	task := "UPID:a:00000001:00000002:67000000:" + kind + ":220:test@pve!id:"
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != "GET" {
			writes.Add(1)
			if r.Method != method || route != path || r.ParseForm() != nil || len(r.Form) > 0 && path != snap || path == snap && r.Form.Get("snapname") != "checkpoint" {
				t.Errorf("unexpected mutation %s %s %v", r.Method, route, r.Form)
			}
			fmt.Fprintf(w, `{"data":%q}`, task)
			return
		}
		changed := writes.Load() > 0
		switch route {
		case "/cluster/resources":
			fmt.Fprint(w, `{"data":[{"type":"lxc","vmid":220,"name":"demo","node":"a","status":"stopped"}]}`)
		case "/nodes/a/storage":
			fmt.Fprint(w, `{"data":[{"storage":"ssd","content":"rootdir","active":1,"enabled":1,"avail":34359738368}]}`)
		case base + "/status/current":
			fmt.Fprintf(w, `{"data":{"vmid":220,"name":"demo","status":"stopped","ha":{"managed":%t}}}`, scenario == "managed")
		case "/nodes/a/storage/ssd/content":
			fmt.Fprint(w, `{"data":[{"volid":"ssd:kept","vmid":220,"size":4294967296}]}`)
		case base + "/feature":
			if r.URL.Query().Get("feature") != "snapshot" || r.URL.Query().Has("snapname") {
				t.Error("wrong feature query")
			}
			fmt.Fprintf(w, `{"data":{"hasFeature":%t}}`, scenario != "unsupported")
		case base + "/config", snap + "/base/config":
			cfg := map[string]any{"hostname": "demo", "memory": 512, "cores": 2, "unprivileged": 1, "rootfs": "ssd:root,size=8G"}
			if scenario == "retained limit" {
				cfg["unused0"] = "ssd:kept"
			}
			if route == base+"/config" {
				cfg["digest"] = "private"
				if changed && scenario != "lost" {
					if scenario == "wrong root" {
						cfg["rootfs"] = "ssd:other,size=8G"
					}
					if scenario == "wrong network" {
						cfg["net0"] = "name=eth0,bridge=vmbr0"
					}
					cfg["memory"] = 768
				}
			} else {
				cfg["memory"] = 768
				cfg["snaptime"] = 101
				switch scenario {
				case "denied bridge":
					cfg["net0"] = "name=eth0,bridge=hidden"
				case "denied storage":
					cfg["rootfs"] = "hidden:root,size=8G"
				case "limit":
					cfg["memory"] = 4096
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"data": cfg})
		case snap:
			current := map[string]any{"name": "current", "running": scenario == "running", "digest": "private"}
			rows := []map[string]any{current}
			if scenario == "wrong parent" {
				rows = append(rows, map[string]any{"name": "older", "snaptime": 100})
			}
			if scenario != "empty" && !(changed && method == "DELETE" && scenario != "not deleted") {
				item := map[string]any{"name": "base", "snaptime": 101, "description": "private"}
				if scenario == "wrong parent" {
					item["parent"] = "older"
				}
				if scenario == "cycle" {
					item["parent"] = "checkpoint"
				}
				if changed && scenario == "other changed" {
					item["snaptime"] = 102
				}
				if scenario == "changed" && prompts.Load() > 0 {
					item["snaptime"] = 202
				}
				if scenario == "incomplete" {
					item["snapstate"] = "prepare"
				}
				current["parent"] = "base"
				if scenario == "cycle" || scenario == "dependent" || scenario == "page" || changed && path == snap {
					rows = append(rows, map[string]any{"name": "checkpoint", "snaptime": 103, "parent": "base"})
					current["parent"] = "checkpoint"
				}
				rows = append(rows, item)
			}
			json.NewEncoder(w).Encode(map[string]any{"data": rows})
		case "/nodes/a/tasks/" + task + "/status":
			fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":"220","type":%q,"user":"test@pve","status":"stopped","exitstatus":"OK"}}`, task, kind)
		default:
			t.Errorf("unexpected GET %s", route)
			w.WriteHeader(400)
		}
	}))
}

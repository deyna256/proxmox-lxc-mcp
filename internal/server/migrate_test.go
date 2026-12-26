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

func TestMigrate(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	for _, tc := range []struct {
		name, extra, status string
		writes, prompts     int32
	}{
		{"nodes denied", "", "", 0, 0},
		{"protected", "", "", 0, 0},
		{"stopped", "", "completed", 1, 1},
		{"preview", `,"dry_run":true`, "preview", 0, 0},
		{"running", "", "", 0, 0},
		{"restart", `,"restart":true`, "completed", 1, 1},
		{"explicit", `,"target_storage":"ssd:fast"`, "completed", 1, 1},
		{"single", `,"target_storage":"fast"`, "completed", 1, 1},
		{"shared", `,"target_storage":"fast"`, "completed", 1, 1},
		{"all shared", `,"target_storage":"private"`, "", 0, 0},
		{"shared replaced", "", "partial", 1, 1},
		{"detached", "", "completed", 1, 1},
		{"detached missing", "", "partial", 1, 1},
		{"linked", "", "", 0, 0},
		{"stale inventory", "", "completed", 1, 1},
		{"snapshot limit", "", "", 0, 0},
		{"no wait", `,"wait":false`, "running", 1, 1},
		{"unknown mapping", `,"target_storage":"typo:fast"`, "", 0, 0},
		{"duplicate mapping", `,"target_storage":"ssd:fast,ssd:ssd"`, "", 0, 0},
		{"denied storage", `,"target_storage":"private"`, "", 0, 0},
		{"cross cluster", `,"target_connection":"other"`, "", 0, 0},
		{"other cluster", "", "", 0, 0},
		{"same node", "", "", 0, 0},
		{"offline", "", "", 0, 0},
		{"blocked", "", "", 0, 0},
		{"ha", "", "", 0, 0},
		{"missing bridge", "", "", 0, 0},
		{"missing source", "", "", 0, 0},
		{"wrong content", "", "", 0, 0},
		{"insufficient space", "", "", 0, 0},
		{"memory", "", "", 0, 0},
		{"snapshot", "", "", 0, 0},
		{"decline", "", "", 0, 1},
		{"stale", "", "", 0, 1},
		{"timeout", `,"timeout":1`, "running", 1, 1},
		{"wrong node", "", "partial", 1, 1},
		{"wrong power", `,"restart":true`, "partial", 1, 1},
		{"wrong identity", "", "partial", 1, 1},
		{"wrong disk", `,"target_storage":"fast"`, "partial", 1, 1},
		{"lost backup", "", "partial", 1, 1},
		{"lost ro", "", "partial", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args map[string]any
			if err := json.Unmarshal([]byte(`{"id":220,"target_node":"b"`+tc.extra+"}"), &args); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "same node":
				args["target_node"] = "a"
			case "other cluster":
				args["target_node"] = "foreign"
			}
			var writes, prompts atomic.Int32
			var finished atomic.Bool
			srv := migrationFixture(t, tc.name, args, &writes, &prompts, &finished)
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Pools: policy.Allowlist{"lab"}, Storages: policy.Allowlist{"ssd", "fast", "shared"}, Bridges: policy.Allowlist{"vmbr0"}, Limits: policy.Limits{Memory: 1024, Disk: 20}})
			if tc.name == "nodes denied" {
				c.Nodes = policy.Allowlist{"a"}
			}
			if tc.name == "protected" {
				c.Protected = []int64{220}
			}
			if tc.name == "no wait" {
				c.Pools = nil
				c.Nodes = policy.Allowlist{"a", "b"}
			}
			server, closeServer, err := newServer(config{Mode: "safe", Connections: map[string]connection{"lab": c}})
			if err != nil {
				t.Fatal(err)
			}
			defer closeServer()
			session := testSession(t, server, &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				prompts.Add(1)
				msg := r.Params.Message
				if writes.Load() != 0 || !strings.Contains(msg, "from a to b") || args["restart"] == true && !strings.Contains(msg, "downtime") {
					t.Errorf("unexpected prompt %q", msg)
				}
				if tc.name == "decline" {
					return &mcp.ElicitResult{Action: "decline"}, nil
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
			}}, nil)
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_migrate", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(result.StructuredContent)
			var out struct {
				Status, Node string
				Target       string `json:"target_node"`
				Observed     string `json:"observed_node"`
				Power        string `json:"observed_state"`
				TaskID       string `json:"task_id"`
			}
			if json.Unmarshal(raw, &out) != nil || out.Status != tc.status || writes.Load() != tc.writes || prompts.Load() != tc.prompts || result.IsError != (tc.status == "" || tc.status == "partial") || strings.Contains(string(raw), "private") {
				t.Fatalf("writes=%d prompts=%d result=%s %v", writes.Load(), prompts.Load(), raw, result.Content)
			}
			if tc.status != "" && (out.Node != "a" || out.Target != "b") {
				t.Fatal(string(raw))
			}
			if tc.status == "completed" && (out.Observed != "b" || out.Power != "stopped" && tc.name != "restart" || tc.name == "restart" && out.Power != "running") {
				t.Fatal(string(raw))
			}
			if tc.status == "running" || tc.name == "stopped" {
				finished.Store(true)
				poll, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "task_get", Arguments: map[string]string{"node": out.Node, "task_id": out.TaskID}})
				if err != nil {
					t.Fatal(err)
				}
				body, _ := json.Marshal(poll.StructuredContent)
				if poll.IsError || !strings.Contains(string(body), `"status":"completed"`) || writes.Load() != 1 {
					t.Fatalf("failed to follow task after migration %v %v", poll, err)
				}
			}
		})
	}
}

func migrationFixture(t *testing.T, scenario string, args map[string]any, writes, prompts *atomic.Int32, finished *atomic.Bool) *httptest.Server {
	const source = "/nodes/a/lxc/220"
	const task = "UPID:a:00000001:00000002:67000000:vzmigrate:220:test@pve!id:"
	var stale atomic.Bool
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != "GET" {
			writes.Add(1)
			if r.Method != "POST" || route != source+"/migrate" || r.ParseForm() != nil {
				t.Errorf("unexpected write %s %s", r.Method, route)
			}
			f := r.Form
			mapping, _ := args["target_storage"].(string)
			if mapping == "fast" {
				mapping = "ssd:fast"
			}
			if f.Get("target") != "b" || f.Get("target-storage") != mapping || f.Has("online") || f.Has("skip-config-check") || f.Has("timeout") || f.Has("restart") != (args["restart"] == true) {
				t.Errorf("unexpected migration %v", f)
			}
			fmt.Fprintf(w, `{"data":%q}`, task)
			return
		}
		changed := writes.Load() > 0
		node, status, uid := "a", "stopped", "demo-uid"
		if args["restart"] == true || scenario == "running" {
			status = "running"
		}
		if changed {
			if scenario != "wrong node" && !(scenario == "stale inventory" && route == "/cluster/resources" && !stale.Swap(true)) {
				node = "b"
			}
			if scenario == "wrong power" {
				status = "stopped"
			}
			if scenario == "wrong identity" {
				uid = "other"
			}
		}
		base := "/nodes/" + node + "/lxc/220"
		switch route {
		case "/cluster/resources":
			fmt.Fprintf(w, `{"data":[{"type":"lxc","vmid":220,"name":"demo","node":%q,"pool":"lab","status":%q}]}`, node, status)
		case "/nodes":
			power := "online"
			if scenario == "offline" {
				power = "offline"
			}
			mem := int64(8589934592)
			if scenario == "memory" {
				mem = 1024
			}
			fmt.Fprintf(w, `{"data":[{"node":"a","status":"online","maxcpu":4},{"node":"b","status":%q,"maxcpu":4,"maxmem":%d,"mem":0}]}`, power, mem)
		case source + "/migrate":
			allowed := "b"
			if scenario == "blocked" {
				allowed = "other"
			}
			fmt.Fprintf(w, `{"data":{"allowed-nodes":[%q],"running":%t}}`, allowed, status == "running")
		case "/nodes/a/storage/ssd/content", "/nodes/b/storage/ssd/content", "/nodes/b/storage/fast/content":
			store := "ssd"
			if strings.Contains(route, "/fast/") {
				store = "fast"
			}
			parent := ""
			if scenario == "linked" {
				parent = "ssd:base"
			}
			extra := ""
			if scenario == "snapshot limit" {
				extra = `,{"volid":"ssd:old","vmid":220,"size":17179869184}`
			}
			if scenario == "detached" || scenario == "detached missing" && !changed {
				extra = `,{"volid":"ssd:kept","vmid":220,"size":1073741824}`
			}
			fmt.Fprintf(w, `{"data":[{"volid":"%s:root","vmid":220,"size":8589934592,"parent":%q},{"volid":"%s:data","vmid":220,"size":2147483648}%s]}`, store, parent, store, extra)
		case "/nodes/a/storage", "/nodes/b/storage":
			if scenario == "missing source" && route == "/nodes/a/storage" {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			kind := "rootdir"
			avail := int64(34359738368)
			if route == "/nodes/b/storage" {
				if scenario == "wrong content" {
					kind = "backup"
				}
				if scenario == "insufficient space" {
					avail = 9 << 30
				}
			}
			backend := "dir"
			if scenario == "snapshot limit" {
				backend = "zfspool"
			}
			fmt.Fprintf(w, `{"data":[{"storage":"ssd","content":%q,"active":1,"enabled":1,"type":%q,"shared":0,"avail":%d},{"storage":"fast","content":"rootdir","active":1,"enabled":1,"type":"lvmthin","shared":0,"avail":34359738368},{"storage":"shared","content":"rootdir","active":1,"enabled":1,"type":"nfs","shared":1,"avail":0}]}`, kind, backend, avail)
		case "/nodes/b/network", "/nodes/a/network":
			fmt.Fprintf(w, `{"data":[{"iface":"vmbr0","type":"bridge","active":%t}]}`, scenario != "missing bridge")
		case base + "/status/current":
			fmt.Fprintf(w, `{"data":{"vmid":220,"name":"demo","uid":%q,"status":%q,"ha":{"managed":%t}}}`, uid, status, scenario == "ha")
		case base + "/config":
			store := "ssd"
			if changed && args["target_storage"] != nil && scenario != "wrong disk" {
				store = "fast"
			}
			if scenario == "all shared" {
				store = "shared"
			}
			mp := store
			if scenario == "shared" || scenario == "shared replaced" {
				mp = "shared"
			}
			digest := "private"
			if scenario == "stale" && prompts.Load() > 0 {
				digest = "changed"
			}
			extra := ""
			if strings.HasPrefix(scenario, "detached") {
				extra = `,"unused0":"ssd:kept"`
			}
			name := "data"
			if flag, ok := strings.CutPrefix(scenario, "lost "); ok && !changed {
				name += "," + flag + "=1"
			}
			if changed && scenario == "shared replaced" {
				name = "other"
			}
			fmt.Fprintf(w, `{"data":{"digest":%q,"hostname":"demo","cores":2,"memory":512,"unprivileged":1,"rootfs":"%s:root,size=8G","mp0":"%s:%s,mp=/data,size=2G","net0":"name=eth0,bridge=vmbr0"%s}}`, digest, store, mp, name, extra)
		case base + "/snapshot":
			extra := ""
			if scenario == "snapshot" || scenario == "snapshot limit" {
				extra = `,{"name":"base","snaptime":100}`
			}
			digest := "private"
			if scenario == "stale" && prompts.Load() > 0 {
				digest = "changed"
			}
			fmt.Fprintf(w, `{"data":[{"name":"current","running":%t,"digest":%q}%s]}`, status == "running", digest, extra)
		case base + "/snapshot/base/config":
			if scenario == "snapshot limit" {
				fmt.Fprint(w, `{"data":{"snaptime":100,"hostname":"demo","memory":512,"unprivileged":1,"rootfs":"ssd:old,size=16G"}}`)
				return
			}
			fmt.Fprint(w, `{"data":{"snaptime":100,"hostname":"demo","memory":512,"unprivileged":1,"rootfs":"ssd:root,size=8G"}}`)
		case "/nodes/a/tasks/" + task + "/status":
			state := "stopped"
			if (scenario == "timeout" || scenario == "no wait") && !finished.Load() {
				state = "running"
			}
			fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":"220","type":"vzmigrate","user":"test@pve","status":%q,"exitstatus":"OK"}}`, task, state)
		default:
			t.Errorf("unexpected GET %s", route)
			w.WriteHeader(400)
		}
	}))
}

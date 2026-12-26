package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDisk(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	const add = `"action":"add","storage":"ssd","mount_path":"/data","size":2`
	const move = `"action":"move","disk":"mp0","target_storage":"fast"`
	const detach = `"action":"detach","disk":"mp0"`
	const remove = `"action":"delete","disk":"unused0","volume_id":"ssd:kept"`
	for _, tc := range []struct {
		name, args, status string
		writes             int32
	}{
		{"add", add, "completed", 1},
		{"duplicate", strings.Replace(add, "/data", "/old", 1), "", 0},
		{"traversal", strings.Replace(add, "/data", "/mnt/../data", 1), "", 0},
		{"injection", strings.Replace(add, "/data", "/data,ro=1", 1), "", 0},
		{"root", strings.Replace(add, "/data", "/", 1), "", 0},
		{"limit", add, "", 0},
		{"move", move, "completed", 1},
		{"move limit", move, "", 0},
		{"move running", move, "", 0},
		{"failed move", move, "failed", 1},
		{"failed after switch", move, "failed", 1},
		{"stalled readback", move + `,"timeout":1`, "failed", 1},
		{"move preview", move + `,"dry_run":true`, "preview", 0},
		{"detach preview", detach + `,"dry_run":true`, "preview", 0},
		{"denied store", strings.Replace(move, "fast", "hidden", 1), "", 0},
		{"missing retained", move, "partial", 1},
		{"detach", detach, "completed", 1},
		{"root detach", `"action":"detach","disk":"rootfs"`, "", 0},
		{"attached", `"action":"delete","disk":"mp0"`, "", 0},
		{"stale slot", strings.Replace(remove, "ssd:kept", "ssd:other", 1), "", 0},
		{"no pin", `"action":"delete","disk":"unused0"`, "", 0},
		{"unknown owner", remove, "partial", 1},
		{"stale size", move, "", 0},
		{"lost original", move, "partial", 1},
		{"pending add", add, "completed", 1},
		{"alias", strings.Replace(remove, "ssd:kept", "ssd:old", 1), "", 0},
		{"delete", remove, "completed", 1},
		{"denied", remove, "", 0},
		{"preview", remove + `,"dry_run":true`, "preview", 0},
		{"retained", remove, "partial", 1},
		{"bind", detach, "", 0},
		{"device", detach, "", 0},
		{"wrong field", detach + `,"storage":"ssd"`, "", 0},
		{"list", `"action":"list"`, "completed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			srv := diskFixture(t, tc.name, &writes)
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Pools: policy.Allowlist{"lab"}, Storages: policy.Allowlist{"ssd", "fast"}, Limits: policy.Limits{Disk: 16}})
			if strings.HasSuffix(tc.name, "limit") {
				c.Limits.Disk = 11
			}
			cfg := config{Mode: "full", Connections: map[string]connection{"lab": c}}
			if tc.name == "denied" || strings.HasSuffix(tc.name, "preview") {
				cfg.Mode = "safe"
			}
			client := connect(t, cfg)
			started := time.Now()
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_disk", Arguments: json.RawMessage(`{"id":220,` + tc.args + `}`)})
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "stalled readback" && time.Since(started) > 2*time.Second {
				t.Fatal("readback restarted timeout")
			}
			raw, _ := json.Marshal(result.StructuredContent)
			var out struct {
				TaskID   string `json:"task_id"`
				Status   string
				Approval bool `json:"approval_required"`
				Disks    []struct {
					Disk, Storage string
					ID            string `json:"volume_id"`
				}
			}
			if json.Unmarshal(raw, &out) != nil || tc.writes != writes.Load() || out.Status != tc.status || result.IsError != (tc.status != "completed" && tc.status != "preview") {
				t.Fatalf("writes=%d result=%s %v", writes.Load(), raw, result.Content)
			}
			if tc.status != "" {
				var structured map[string]any
				if err := json.Unmarshal(raw, &structured); err != nil {
					t.Fatal(err)
				}
				if err := client.outputs["lxc_disk"].Validate(structured); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "move" {
				poll, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "task_get", Arguments: map[string]string{"node": "a", "task_id": out.TaskID}})
				if err != nil || poll.IsError || writes.Load() != 1 {
					t.Fatalf("move task lookup failed: %v", err)
				}
			}
			if tc.name == "alias" && !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "still referenced") {
				t.Fatal("expected alias denial")
			}
			if tc.name == "pending add" && (!strings.Contains(string(raw), `"pending_disks"`) || !strings.Contains(string(raw), `"restart_required":true`)) {
				t.Fatal(string(raw))
			}
			if strings.HasSuffix(tc.name, "preview") && !out.Approval {
				t.Error("missing approval")
			}
			ids := map[string]string{}
			for _, d := range out.Disks {
				ids[d.Disk] = d.ID
			}
			switch tc.name {
			case "move", "detach":
				if ids["unused0"] != "ssd:old" || tc.name == "move" && ids["mp0"] != "fast:new" {
					t.Fatal(string(raw))
				}
			case "failed after switch":
				if ids["mp0"] != "fast:new" || ids["unused0"] != "ssd:old" {
					t.Fatal(string(raw))
				}
			case "failed move", "list":
				if ids["mp0"] != "ssd:old" || tc.name == "list" && ids["unused0"] != "ssd:kept" {
					t.Fatal(string(raw))
				}
			case "delete":
				if ids["unused0"] != "" || ids["mp0"] != "ssd:old" {
					t.Fatal(string(raw))
				}
			case "add":
				if ids["mp1"] != "ssd:new" {
					t.Fatal(string(raw))
				}
			}
		})
	}
}

func diskFixture(t *testing.T, scenario string, writes *atomic.Int32) *httptest.Server {
	const task = "UPID:a:00000001:00000002:67000000:move_volume:220:test@pve!id:"
	const base = "/nodes/a/lxc/220"
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != "GET" {
			writes.Add(1)
			if r.ParseForm() != nil || r.Form.Get("digest") != "d" {
				t.Error("missing digest")
			}
			if path == base+"/move_volume" {
				if r.Method != "POST" || r.Form.Get("volume") != "mp0" || r.Form.Get("storage") != "fast" || r.Form.Has("delete") {
					t.Error(r.Form)
				}
				fmt.Fprintf(w, `{"data":%q}`, task)
				return
			}
			if path != base+"/config" || r.Method != "PUT" {
				t.Errorf("unexpected write %s", path)
			}
			switch scenario {
			case "add", "pending add":
				if r.Form.Get("mp1") != "ssd:2,mp=/data" {
					t.Error(r.Form)
				}
			case "detach":
				if r.Form.Get("delete") != "mp0" {
					t.Error(r.Form)
				}
			case "delete", "retained", "unknown owner":
				if r.Form.Get("delete") != "unused0" {
					t.Error(r.Form)
				}
			default:
				t.Errorf("unexpected write %s", scenario)
			}
			fmt.Fprint(w, `{"data":null}`)
			return
		}
		changed := writes.Load() > 0
		switch path {
		case "/cluster/resources":
			if changed && scenario == "stalled readback" {
				select {
				case <-r.Context().Done():
					return
				case <-time.After(3 * time.Second):
				}
			}
			fmt.Fprint(w, `{"data":[{"type":"lxc","vmid":220,"name":"demo","node":"a","pool":"lab","status":"stopped"}]}`)
		case base + "/status/current":
			status := "stopped"
			if scenario == "move running" || scenario == "pending add" {
				status = "running"
			}
			fmt.Fprintf(w, `{"data":{"vmid":220,"name":"demo","status":%q}}`, status)
		case "/nodes/a/storage":
			fmt.Fprint(w, `{"data":[{"storage":"ssd","content":"rootdir","active":1,"enabled":1,"avail":34359738368},{"storage":"fast","content":"rootdir","active":1,"enabled":1,"avail":34359738368}]}`)
		case "/nodes/a/storage/ssd/content":
			if r.URL.Query().Get("vmid") != "220" {
				t.Error("missing VMID")
			}
			if changed && scenario == "delete" {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			if changed && scenario == "unknown owner" {
				fmt.Fprint(w, `{"data":[{"volid":"ssd:kept","size":1073741824}]}`)
				return
			}
			if changed && scenario == "lost original" {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			size := int64(2) << 30
			if scenario == "stale size" {
				size *= 2
			}
			fmt.Fprintf(w, `{"data":[{"volid":"ssd:old","vmid":220,"size":%d},{"volid":"ssd:kept","vmid":220,"size":1073741824}]}`, size)
		case base + "/pending":
			fmt.Fprint(w, `{"data":[]}`)
		case base + "/config":
			cfg := map[string]any{"digest": "d", "hostname": "demo", "cores": 2, "unprivileged": 1, "rootfs": "ssd:root,size=8G", "mp0": "ssd:old,mp=/old,size=2G"}
			switch scenario {
			case "device":
				cfg["dev0"] = "/dev/example"
			case "bind":
				cfg["mp0"] = "/host,mp=/old,size=2G"
			case "alias":
				cfg["unused0"] = "ssd:old"
			case "stale slot", "unknown owner", "delete", "retained", "denied", "preview", "list":
				if !changed {
					cfg["unused0"] = "ssd:kept"
				}
			case "add", "pending add":
				if changed && (scenario == "add" || r.URL.Query().Get("current") == "") {
					cfg["mp1"] = "ssd:new,mp=/data,size=2G"
				}
			case "move", "failed after switch", "lost original", "missing retained":
				if changed {
					cfg["mp0"] = "fast:new,mp=/old,size=2G"
					if scenario == "failed after switch" || scenario == "move" || scenario == "lost original" {
						cfg["unused0"] = "ssd:old"
					}
				}
			case "detach":
				if changed {
					delete(cfg, "mp0")
					cfg["unused0"] = "ssd:old"
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"data": cfg})
		case "/nodes/a/tasks/" + task + "/status":
			exit := "OK"
			if strings.HasPrefix(scenario, "failed") || scenario == "stalled readback" {
				exit = "failed"
			}
			fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":"220","type":"move_volume","user":"test@pve","status":"stopped","exitstatus":%q}}`, task, exit)
		default:
			t.Errorf("unexpected request %s", path)
			w.WriteHeader(400)
		}
	}))
}

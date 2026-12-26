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

func TestUpdate(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	for _, tc := range []struct {
		name, mode, tool, args, status string
		writes                         int32
	}{
		{"list", "readonly", "lxc_disk", `{"id":220,"action":"list"}`, "completed", 0},
		{"list extra", "readonly", "lxc_disk", `{"id":220,"action":"list","size":12}`, "", 0},
		{"disabled list", "full", "lxc_disk", `{"id":220,"action":"list"}`, "", 0},
		{"disabled resize", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"rootfs","size":12}`, "", 0},
		{"unsupported", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"unused0","size":12}`, "", 0},
		{"bind", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"mp0","size":8}`, "", 0},
		{"shrink", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"rootfs","size":5}`, "", 0},
		{"limit", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"rootfs","size":13}`, "", 0},
		{"mp resize", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"mp0","size":8}`, "completed", 1},
		{"pending replacement", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"mp0","size":8}`, "", 0},
		{"post replacement", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"rootfs","size":12}`, "partial", 1},
		{"uncapped", "full", "lxc_update", `{"id":220,"memory":2048}`, "", 0},
		{"inconsistent", "full", "lxc_update", `{"id":220,"memory":2048}`, "partial", 1},
		{"long description", "full", "lxc_update", `{"id":220,"dry_run":true,"description":"` + strings.Repeat("x", 8193) + `"}`, "", 0},
		{"metadata", "full", "lxc_update", `{"id":220,"tags":["Web","db"],"description":"notes","hostname":"renamed","swap":0,"onboot":false}`, "completed", 1},
		{"resize", "full", "lxc_disk", `{"id":220,"action":"resize","disk":"rootfs","size":12}`, "completed", 1},
		{"denied", "safe", "lxc_disk", `{"id":220,"action":"resize","disk":"rootfs","size":12}`, "", 0},
		{"reduction", "safe", "lxc_update", `{"id":220,"memory":512,"dry_run":true}`, "preview", 0},
		{"unapproved", "safe", "lxc_update", `{"id":220,"memory":512}`, "", 0},
		{"stale", "full", "lxc_update", `{"id":220,"memory":2048}`, "", 0},
		{"empty", "full", "lxc_update", `{"id":220}`, "", 0},
		{"pending", "full", "lxc_update", `{"name":"demo","memory":2048}`, "completed", 1},
		{"applied", "safe", "lxc_update", `{"id":220,"memory":2048}`, "completed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			srv := updateFixture(t, tc.name, &writes)
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Pools: policy.Allowlist{"lab"}, Limits: policy.Limits{Disk: 16}})
			if tc.name == "uncapped" {
				c.Limits.Cores = 2
			}
			cfg := config{Connections: map[string]connection{"lab": c}, Mode: tc.mode}
			if strings.HasPrefix(tc.name, "disabled ") {
				cfg.DisabledTools = []string{"lxc_disk." + strings.TrimPrefix(tc.name, "disabled ")}
			}
			client := connect(t, cfg)
			res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: json.RawMessage(tc.args)})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(res.StructuredContent)
			if tc.status != "" {
				var content map[string]any
				if err := json.Unmarshal(raw, &content); err != nil {
					t.Fatal(err)
				}
				if err := client.outputs[tc.tool].Validate(content); err != nil {
					t.Fatal(err)
				}
			}
			var out struct {
				Status   string
				Approval bool  `json:"approval_required"`
				Restart  *bool `json:"restart_required"`
				Disks    []map[string]any
				Observed *containerDetails
			}
			if json.Unmarshal(raw, &out) != nil || out.Status != tc.status || res.IsError != (tc.status == "" || tc.status == "partial") || writes.Load() != tc.writes || strings.Contains(string(raw), "private") {
				t.Fatalf("writes=%d result=%s text=%v", writes.Load(), raw, res.Content)
			}
			switch tc.name {
			case "list":
				if len(out.Disks) != 2 || out.Disks[1]["mount_path"] != "/data" {
					t.Fatal(string(raw))
				}
			case "reduction":
				if !out.Approval {
					t.Fatal("missing approval")
				}
			case "pending", "applied", "resize":
				if out.Observed == nil || out.Restart == nil || *out.Restart != (tc.name == "pending" || tc.name == "resize") {
					t.Fatal(string(raw))
				}
			}
		})
	}
}

func updateFixture(t *testing.T, scenario string, writes *atomic.Int32) *httptest.Server {
	t.Helper()
	var reads atomic.Int32
	const task = "UPID:a:00000001:00000002:67000000:resize:220:test@pve!id:"
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != "GET" {
			writes.Add(1)
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			if r.Method != "PUT" || r.Form.Get("digest") != "private" {
				t.Errorf("unexpected write %s %s", r.Method, path)
			}
			switch path {
			case "/nodes/a/lxc/220/resize":
				if scenario == "mp resize" {
					if r.Form.Get("size") != "8G" || r.Form.Get("disk") != "mp0" {
						t.Errorf("wrong mount point: %v", r.Form)
					}
				} else if r.Form.Get("size") != "12G" || r.Form.Get("disk") != "rootfs" {
					t.Errorf("wrong resize: %v", r.Form)
				}
				fmt.Fprintf(w, `{"data":%q}`, task)
			case "/nodes/a/lxc/220/config":
				if scenario == "metadata" {
					if r.Form.Get("hostname") != "renamed" || r.Form.Get("description") != "notes" || r.Form.Get("tags") != "Web;db" || r.Form.Get("swap") != "0" || !r.Form.Has("onboot") {
						t.Errorf("metadata form: %v", r.Form)
					}
				} else if len(r.Form) != 2 || r.Form.Get("memory") != "2048" {
					t.Errorf("unexpected config fields: %v", r.Form)
				}
				fmt.Fprint(w, `{"data":null}`)
			default:
				t.Errorf("unexpected mutation %s", path)
				w.WriteHeader(400)
			}
			return
		}
		data := map[string]string{
			"/nodes":                             `[{"node":"a","status":"online","maxcpu":4,"maxmem":8589934592,"mem":0}]`,
			"/nodes/a/storage":                   `[{"storage":"ssd","content":"rootdir","type":"zfspool","active":1,"enabled":1,"avail":34359738368}]`,
			"/cluster/resources":                 `[{"type":"lxc","vmid":220,"name":"demo","node":"a","pool":"lab","status":"running"}]`,
			"/nodes/a/lxc/220/status/current":    `{"vmid":220,"name":"demo","status":"running","cpus":2}`,
			"/nodes/a/lxc/220/config":            `{"digest":"private","hostname":"demo","memory":1024,"cores":2,"unprivileged":1,"rootfs":"ssd:subvol-220-disk-0,size=8G","mp0":"ssd:subvol-220-disk-1,mp=/data,size=4G"}`,
			"/nodes/a/lxc/220/pending":           `[{"key":"memory","value":1024}]`,
			"/nodes/a/tasks/" + task + "/status": fmt.Sprintf(`{"node":"a","upid":%q,"id":"220","type":"resize","user":"test@pve","status":"stopped","exitstatus":"OK"}`, task),
		}
		raw, ok := data[path]
		if !ok {
			t.Errorf("unexpected GET %s", path)
			w.WriteHeader(400)
			return
		}
		if strings.HasSuffix(path, "/config") {
			if scenario == "metadata" {
				raw = strings.Replace(raw, `"cores":2`, `"cores":2,"onboot":1`, 1)
			}
			if r.URL.Query().Get("current") == "" {
				if scenario == "pending replacement" {
					raw = strings.Replace(raw, "disk-1", "disk-2", 1)
				}
				if scenario == "uncapped" {
					raw = strings.Replace(raw, `"cores":2,`, "", 1)
				}
			}
			if scenario == "stale" && reads.Add(1) > 2 {
				raw = strings.Replace(raw, "private", "new", 1)
			}
			if scenario == "bind" {
				raw = strings.Replace(raw, "ssd:subvol-220-disk-1", "/private", 1)
			}
		}
		if writes.Load() > 0 {
			switch scenario {
			case "mp resize":
				raw = strings.Replace(raw, "size=4G", "size=8G", 1)
			case "post replacement":
				raw = strings.Replace(raw, "disk-0,size=8G", "disk-2,size=12G", 1)
			case "metadata":
				if strings.HasSuffix(path, "/config") {
					raw = strings.Replace(raw, `"onboot":1`, `"onboot":0,"swap":0,"description":"notes\n","tags":"db;web"`, 1)
				}
				if path != "/cluster/resources" {
					raw = strings.Replace(raw, "demo", "renamed", 1)
				}
			case "inconsistent":
				if strings.HasSuffix(path, "/pending") {
					raw = `[{"key":"memory","value":1024,"pending":2048}]`
				}
			case "resize":
				if strings.HasSuffix(path, "/pending") {
					raw = `[{"key":"memory","value":1024,"pending":2048}]`
				}
				raw = strings.Replace(raw, "size=8G", "size=12G", 1)
			case "pending":
				if strings.HasSuffix(path, "/config") && r.URL.Query().Get("current") == "" {
					raw = strings.Replace(raw, "1024", "2048", 1)
				}
				if strings.HasSuffix(path, "/pending") {
					raw = `[{"key":"memory","value":1024,"pending":2048}]`
				}
			case "applied":
				raw = strings.Replace(raw, "1024", "2048", 1)
			}
		}
		fmt.Fprintf(w, `{"data":%s}`, raw)
	}))
}

func TestResizeApproval(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	var writes, prompts atomic.Int32
	srv := updateFixture(t, "resize", &writes)
	defer srv.Close()
	c := connection{URL: testEndpoint(t, srv.URL), Token: "test@pve!id=secret", CAFile: testCA(t, srv)}
	server, closeServer, err := newServer(config{Mode: "safe", Connections: map[string]connection{"lab": c}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeServer)
	opts := &mcp.ClientOptions{ElicitationHandler: func(ctx context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		prompts.Add(1)
		if writes.Load() != 0 || !strings.Contains(r.Params.Message, "rootfs") || !strings.Contains(r.Params.Message, "12 GiB") {
			t.Errorf("unexpected prompt: %s", r.Params.Message)
		}
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
	}}
	client := testSession(t, server, opts, nil)
	res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_disk", Arguments: map[string]any{"id": 220, "action": "resize", "disk": "rootfs", "size": 12}})
	if err != nil || res.IsError || prompts.Load() != 1 || writes.Load() != 1 {
		t.Fatalf("approval failed: %v %v", res, err)
	}
}

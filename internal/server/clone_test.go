package server

import (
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

func TestClone(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	for _, tc := range []struct {
		name   string
		args   map[string]any
		status string
		writes int32
	}{
		{"defaults", map[string]any{"template": "base", "cores": 1, "swap": 0, "dry_run": true}, "preview", 0},
		{"swap zero", map[string]any{"template": "base", "swap": 0}, "completed", 2},
		{"update lost", map[string]any{"template": "base", "memory": 2048, "start": true}, "partial", 2},
		{"grow", map[string]any{"template": "base", "memory": 2048, "disk": 16, "start": true}, "completed", 4},
		{"duplicate", map[string]any{"template": "base"}, "", 0},
		{"managed limit", map[string]any{"template": "base"}, "", 0},
		{"bind", map[string]any{"template": "base"}, "", 0},
		{"full", map[string]any{"template": "base"}, "completed", 1},
		{"linked", map[string]any{"template": "200", "clone_mode": "linked"}, "completed", 1},
		{"unsupported", map[string]any{"template": "base", "clone_mode": "linked"}, "", 0},
		{"shrink", map[string]any{"template": "base", "disk": 4}, "", 0},
		{"conflict", map[string]any{"template": "base", "os": "debian-13"}, "", 0},
		{"preview", map[string]any{"template": "base", "dry_run": true, "memory": 2048}, "preview", 0},
		{"no wait", map[string]any{"template": "base", "memory": 2048, "wait": false, "start": true}, "running", 1},
		{"disk replaced", map[string]any{"template": "base", "memory": 2048, "start": true}, "partial", 2},
		{"mac changed", map[string]any{"template": "base", "memory": 2048, "start": true}, "partial", 2},
		{"mac copied", map[string]any{"template": "base", "start": true}, "partial", 1},
		{"override", map[string]any{"template": "base", "memory": 2048}, "completed", 2},
		{"partial", map[string]any{"template": "base", "memory": 2048, "start": true}, "partial", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			srv := cloneFixture(t, tc.name, &writes)
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Pools: policy.Allowlist{"lab"}})
			if tc.name == "managed limit" {
				c.Limits.Disk = 14
			}
			mode := "full"
			if tc.name == "defaults" {
				mode = "safe"
			}
			client := connect(t, config{Connections: map[string]connection{"lab": c}, Mode: mode})
			args := map[string]any{"hostname": "demo", "start": false}
			for k, v := range tc.args {
				args[k] = v
			}
			res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_create", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(res.StructuredContent)
			var out writeResult
			if json.Unmarshal(raw, &out) != nil || out.Status != tc.status || writes.Load() != tc.writes || res.IsError != (tc.status == "" || tc.status == "partial") {
				t.Fatalf("writes=%d result=%s text=%v", writes.Load(), raw, res.Content)
			}
			if tc.name == "defaults" && (!out.Approval || len(out.Steps) != 2 || !strings.Contains(out.Steps[1].Effect, "0 MiB swap")) {
				t.Fatalf("missing approval for reduction: %s", raw)
			}
			if tc.name == "update lost" && (out.Code != "submission_unknown" || strings.Join(out.RemainingSteps, ",") != "lxc_power.start") {
				t.Fatalf("unsafe recovery: %s", raw)
			}
			if (tc.name == "no wait" || tc.name == "partial") && strings.Join(out.RemainingSteps, ",") != "lxc_update,lxc_power.start" {
				t.Errorf("remaining steps: %v", out.RemainingSteps)
			}
		})
	}
}

func cloneFixture(t *testing.T, scenario string, writes *atomic.Int32) *httptest.Server {
	t.Helper()
	const resize = "UPID:a:00000001:00000002:67000000:resize:220:test@pve!id:"
	const start = "UPID:a:00000001:00000002:67000000:vzstart:220:test@pve!id:"
	const task = "UPID:a:00000001:00000002:67000000:vzclone:200:test@pve!id:"
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		n := writes.Load()
		memory := 1024
		if n > 1 && scenario != "swap zero" {
			memory = 2048
		}
		data := map[string]string{
			"/nodes":                             `[{"node":"a","status":"online","maxcpu":4,"maxmem":8589934592,"mem":0}]`,
			"/nodes/a/version":                   `{"version":"9.3.1"}`,
			"/nodes/a/storage":                   `[{"storage":"ssd","content":"rootdir","type":"zfspool","active":1,"enabled":1,"avail":34359738368}]`,
			"/nodes/a/network":                   `[{"iface":"vmbr0","type":"bridge","active":1}]`,
			"/pools":                             `[{"poolid":"lab"}]`,
			"/cluster/nextid":                    `"220"`,
			"/cluster/resources":                 `[{"type":"lxc","vmid":200,"name":"base","node":"a","pool":"lab","status":"stopped","template":1}]`,
			"/nodes/a/lxc/200/config":            `{"digest":"original","hostname":"base","template":1,"memory":1024,"cores":3,"unprivileged":1,"rootfs":"ssd:base-200-disk-0,size=12G","net0":"name=eth0,bridge=vmbr0,ip=dhcp,hwaddr=02:00:00:00:00:01"}`,
			"/nodes/a/lxc/200/feature":           fmt.Sprintf(`{"hasFeature":%t,"nodes":["a"]}`, scenario != "unsupported"),
			"/nodes/a/tasks/" + task + "/status": fmt.Sprintf(`{"node":"a","upid":%q,"id":"200","type":"vzclone","user":"test@pve","status":"stopped","exitstatus":"OK"}`, task),
			"/nodes/a/lxc/220/config":            fmt.Sprintf(`{"digest":"fresh","hostname":"demo","memory":%d,"cores":3,"unprivileged":1,"rootfs":"ssd:subvol-220-disk-0,size=12G","net0":"name=eth0,bridge=vmbr0,ip=dhcp,hwaddr=02:00:00:00:00:02"}`, memory),
			"/nodes/a/lxc/220/status/current":    `{"vmid":220,"name":"demo","status":"stopped"}`,
			"/nodes/a/lxc/220/pending":           fmt.Sprintf(`[{"key":"memory","value":%d},{"key":"hostname","value":"demo"},{"key":"cores","value":3},{"key":"unprivileged","value":1}]`, memory),
		}
		const key = "/nodes/a/lxc/220/config"
		if scenario == "mac copied" || scenario == "mac changed" && n > 1 {
			data[key] = strings.Replace(data[key], "00:02", "00:01", 1)
		}
		if scenario == "disk replaced" && n > 1 {
			data[key] = strings.Replace(data[key], "disk-0", "disk-1", 1)
		}
		if scenario == "defaults" {
			data["/nodes/a/lxc/200/config"] = strings.Replace(data["/nodes/a/lxc/200/config"], `"memory":1024,"cores":3,`, "", 1)
		}
		if scenario == "swap zero" && n > 1 {
			data["/nodes/a/lxc/220/config"] = strings.Replace(data["/nodes/a/lxc/220/config"], `"memory":`, `"swap":0,"memory":`, 1)
		}
		if scenario == "duplicate" {
			data["/cluster/resources"] = strings.TrimSuffix(data["/cluster/resources"], "]") + `,{"type":"lxc","vmid":201,"name":"base","node":"a","pool":"lab","status":"stopped","template":1}]`
		}
		if scenario == "managed limit" || scenario == "bind" {
			mount := "ssd:base-200-disk-1,size=4G,mp=/data"
			if scenario == "bind" {
				mount = "/mnt/data,mp=/data"
			}
			data["/nodes/a/lxc/200/config"] = strings.TrimSuffix(data["/nodes/a/lxc/200/config"], "}") + fmt.Sprintf(`,"mp0":%q}`, mount)
		}
		if scenario == "grow" {
			for kind, upid := range map[string]string{"resize": resize, "vzstart": start} {
				data["/nodes/a/tasks/"+upid+"/status"] = fmt.Sprintf(`{"node":"a","upid":%q,"id":"220","type":%q,"user":"test@pve","status":"stopped","exitstatus":"OK"}`, upid, kind)
			}
			const configPath = "/nodes/a/lxc/220/config"
			if n >= 2 {
				data[configPath] = strings.Replace(data[configPath], "fresh", "updated", 1)
			}
			if n >= 3 {
				data[configPath] = strings.Replace(data[configPath], "12G", "16G", 1)
			}
			if n >= 4 {
				data["/nodes/a/lxc/220/status/current"] = `{"vmid":220,"name":"demo","status":"running"}`
			}
		}
		if n > 0 && scenario != "partial" {
			data["/cluster/resources"] = `[{"type":"lxc","vmid":220,"name":"demo","node":"a","pool":"lab","status":"stopped"}]`
		}
		if r.Method != "GET" {
			writes.Add(1)
			if err := r.ParseForm(); err != nil {
				t.Error(err)
			}
			switch r.Method + " " + path {
			case "POST /nodes/a/lxc/200/clone":
				full := r.Form.Get("full")
				if (full == "1" || full == "true") != (scenario != "linked") || r.Form.Get("newid") != "220" || r.Form.Get("hostname") != "demo" || scenario == "linked" && r.Form.Has("storage") {
					t.Errorf("clone form: %v", r.Form)
				}
				fmt.Fprintf(w, `{"data":%q}`, task)
			case "PUT /nodes/a/lxc/220/resize":
				if r.Form.Get("digest") != "updated" || r.Form.Get("size") != "16G" || r.Form.Get("disk") != "rootfs" {
					t.Errorf("resize form: %v", r.Form)
				}
				fmt.Fprintf(w, `{"data":%q}`, resize)
			case "POST /nodes/a/lxc/220/status/start":
				fmt.Fprintf(w, `{"data":%q}`, start)
			case "PUT /nodes/a/lxc/220/config":
				if scenario == "update lost" {
					panic(http.ErrAbortHandler)
				}
				if scenario == "swap zero" {
					if r.Form.Get("swap") != "0" || r.Form.Has("memory") {
						t.Errorf("wrong swap update: %v", r.Form)
					}
				} else if r.Form.Get("digest") != "fresh" || r.Form.Get("memory") != "2048" || r.Form.Has("cores") {
					t.Errorf("override form: %v", r.Form)
				}
				fmt.Fprint(w, `{"data":null}`)
			default:
				t.Errorf("unexpected write %s %s", r.Method, path)
				w.WriteHeader(400)
			}
			return
		}
		raw, ok := data[path]
		if !ok {
			t.Errorf("unexpected %s", path)
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `{"data":%s}`, raw)
	}))
}

func TestCloneSources(t *testing.T) {
	cfg := config{Presets: map[string]preset{"image": {OS: "debian-13"}, "clone": {Template: "base"}, "invalid": {Template: "base", Memory: 8}}}
	a := createArgs{Hostname: "demo", Preset: "image", Template: "200"}
	r, err := a.resolve(&cfg, connection{})
	if err != nil || r.Template != "200" || r.OS != "" || r.Cores != 0 || r.Swap != nil {
		t.Fatalf("explicit template: %+v %v", r, err)
	}
	a.Template, a.Preset, a.OS = "", "clone", "debian-13"
	r, err = a.resolve(&cfg, connection{})
	if err != nil || r.OS != "debian-13" || r.Template != "" || r.Memory != 512 {
		t.Fatalf("explicit image: %+v %v", r, err)
	}
	a.Preset, a.OS = "invalid", ""
	if _, err := a.resolve(&cfg, connection{}); err == nil {
		t.Fatal("invalid preset memory accepted")
	}
}

func TestManagedVolume(t *testing.T) {
	v, err := parseVolume("rootfs", "ssd:base-200-disk-0,size=1536M")
	if err != nil || v.Bytes != 1536<<20 || v.gib() != 2 {
		t.Fatalf("volume: %+v %v", v, err)
	}
	for _, spec := range []string{"ssd:base-200-disk-0", "/host/path,size=1G", "ssd:vol,size=0G", "ssd:vol,size=999999999999G"} {
		if _, err := parseVolume("mp0", spec); err == nil {
			t.Errorf("accepted %s", spec)
		}
	}
}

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

const testPublicKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA demo"
const debianImage = "debian-13-standard_13.1-1_amd64.tar.zst"

func TestCreate(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	for _, tc := range []struct {
		name   string
		args   map[string]any
		status string
		writes int32
	}{
		{"preview", map[string]any{"dry_run": true}, "preview", 0},
		{"download disabled", map[string]any{"auto_download": false}, "", 0},
		{"conflict", map[string]any{"vmid": 220}, "", 0},
		{"ambiguous", nil, "", 0},
		{"third party", nil, "", 0},
		{"stale storage", nil, "partial", 1},
		{"empty download", nil, "partial", 1},
		{"local changed", map[string]any{"template_storage": "ssd"}, "", 0},
		{"local empty", map[string]any{"template_storage": "ssd"}, "", 0},
		{"inventory lag", nil, "completed", 3},
		{"wrong disk", nil, "partial", 2},
		{"wrong network", nil, "partial", 2},
		{"wrong onboot", nil, "partial", 2},
		{"wrong swap", nil, "partial", 2},
		{"wrong privileges", nil, "partial", 2},
		{"wrong memory", nil, "partial", 2},
		{"local", map[string]any{"auto_download": false, "dry_run": true}, "preview", 0},
		{"local create", map[string]any{"auto_download": false, "start": false, "ssh_public_keys": []string{testPublicKey}, "networks": []network{{ID: "net0", Bridge: "vmbr0", IP: "192.0.2.10/24"}}}, "completed", 1},
		{"unknown preset", map[string]any{"preset": "other"}, "", 0},
		{"invalid key", map[string]any{"ssh_public_keys": []string{"private"}}, "", 0},
		{"no wait", map[string]any{"wait": false}, "running", 1},
		{"start", nil, "completed", 3},
		{"stopped", map[string]any{"start": false}, "completed", 2},
		{"timeout", map[string]any{"timeout": 1}, "running", 2},
		{"wrong guest", nil, "partial", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes atomic.Int32
			srv := createFixture(t, tc.name, &writes)
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Pools: policy.Allowlist{"lab"}})
			client := connect(t, config{Connections: map[string]connection{"lab": c}, Mode: "full", Presets: map[string]preset{"dev": {OS: "debian-13", Cores: 2, Memory: 1024}}})
			args := map[string]any{"hostname": "demo", "preset": "dev", "memory": 2048}
			for k, v := range tc.args {
				args[k] = v
			}
			res, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_create", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(res.StructuredContent)
			if strings.Contains(string(raw), "ssh-ed25519") {
				t.Fatal("exposed SSH key")
			}
			var out writeResult
			if json.Unmarshal(raw, &out) != nil || out.Status != tc.status || writes.Load() != tc.writes || res.IsError != (tc.status == "" || tc.status == "partial") {
				t.Fatalf("writes=%d result=%s text=%v", writes.Load(), raw, res.Content)
			}
			if tc.status != "" {
				var result map[string]any
				if err := json.Unmarshal(raw, &result); err != nil {
					t.Fatal(err)
				}
				if err := client.outputs["lxc_create"].Validate(result); err != nil {
					t.Fatal(err)
				}
			}
			if tc.status == "completed" && (out.Observed == nil || out.Observed.Container.Status != map[int32]string{1: "stopped", 2: "stopped", 3: "running"}[tc.writes]) {
				t.Fatalf("observed %s", raw)
			}
			count := 3
			if tc.name == "local" {
				count = 2
			}
			if tc.status == "preview" && (len(out.Steps) != count || out.ID != 220) {
				t.Fatalf("preview %s", raw)
			}
			if tc.name == "no wait" {
				poll, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "task_get", Arguments: map[string]string{"node": "a", "task_id": out.TaskID}})
				if err != nil || poll.IsError || writes.Load() != 1 {
					t.Fatalf("download poll failed: %v %v", poll, err)
				}
			}
			if tc.name == "ambiguous" && !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "bridge") {
				t.Fatal("missing bridge diagnostic")
			}
			if tc.status == "running" && len(out.RemainingSteps) != int(3-tc.writes) {
				t.Fatalf("remaining %s", raw)
			}
		})
	}
}

func TestCreateDefaults(t *testing.T) {
	cfg, err := loadConfig(configFile(t, `mode: safe
defaults:
  memory: 1024
  disk: 16
  start: true
connections:
  lab:
    url: https://pve.example
    token: user@pve!test=secret
    auto_download: false
    defaults:
      memory: 2048
      storage: data
      template_storage: local
presets:
  dev:
    os: debian-13
    cores: 2
    disk: 24
`))
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Connections["lab"]
	args := createArgs{Hostname: "demo", Preset: "dev", Cores: new(3), Swap: new(0), Start: new(false)}
	r, err := args.resolve(&cfg, c)
	if err != nil || r.Cores != 3 || r.Memory != 2048 || r.Disk != 24 || r.Storage != "data" || r.TemplateStorage != "local" || *r.Swap != 0 || *r.Start || !*r.Unprivileged || *c.AutoDownload {
		t.Fatalf("defaults: %+v %v", r, err)
	}
}

func TestCreateNetworks(t *testing.T) {
	for _, bad := range [][]network{
		{{ID: "net0", Name: "eth0,bridge=other"}},
		{{ID: "net0", Bridge: "other"}},
		{{ID: "net0", IP: "::1/128"}},
		{{ID: "net0", IP6: "192.0.2.1/24"}},
		{{ID: "net0"}, {ID: "net0"}},
	} {
		if _, _, err := resolveNetworks(bad, []string{"vmbr0"}); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
}

func createFixture(t *testing.T, scenario string, writes *atomic.Int32) *httptest.Server {
	t.Helper()
	var lag, lookups atomic.Int32
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		n := writes.Load()
		local := strings.HasPrefix(scenario, "local")
		if local {
			n++
		}
		state := "stopped"
		if n == 3 {
			state = "running"
		}
		image := "ssd:vztmpl/" + debianImage
		data := map[string]string{
			"/nodes":                          `[{"node":"a","status":"online","maxcpu":4,"maxmem":8589934592,"mem":0}]`,
			"/nodes/a/version":                `{"version":"9.3.1"}`,
			"/nodes/a/storage":                `[{"storage":"ssd","content":"rootdir,vztmpl","type":"dir","active":1,"enabled":1,"avail":34359738368}]`,
			"/nodes/a/network":                `[{"iface":"vmbr0","type":"bridge","active":1}]`,
			"/pools":                          `[{"poolid":"lab"}]`,
			"/cluster/nextid":                 `"220"`,
			"/nodes/a/storage/ssd/content":    `[]`,
			"/nodes/a/aplinfo":                fmt.Sprintf(`[{"template":%q,"type":"lxc","source":"http://download.proxmox.com/images"}]`, debianImage),
			"/cluster/resources":              fmt.Sprintf(`[{"type":"lxc","vmid":220,"name":"demo","node":"a","pool":"lab","status":%q}]`, state),
			"/nodes/a/lxc/220/status/current": fmt.Sprintf(`{"vmid":220,"name":"demo","status":%q}`, state),
			"/nodes/a/lxc/220/pending":        `[{"key":"memory","value":2048},{"key":"hostname","value":"demo"},{"key":"cores","value":2},{"key":"unprivileged","value":1}]`,
		}
		if scenario == "third party" {
			data["/nodes/a/aplinfo"] = strings.ReplaceAll(data["/nodes/a/aplinfo"], "download.proxmox.com", "other.example")
		}
		ip := "dhcp"
		if local {
			ip = "192.0.2.10/24"
		}
		cfg := fmt.Sprintf(`{"digest":"abc","hostname":"demo","memory":2048,"cores":2,"swap":512,"unprivileged":1,"onboot":0,"rootfs":"ssd:vol,size=8G","net0":"name=eth0,bridge=vmbr0,ip=%s,type=veth,hwaddr=02:00:00:00:00:01"}`, ip)
		switch scenario {
		case "wrong network":
			cfg = strings.Replace(cfg, "ip=dhcp", "ip=manual", 1)
		case "wrong disk":
			cfg = strings.Replace(cfg, "8G", "2G", 1)
		case "wrong swap":
			cfg = strings.Replace(cfg, "512", "256", 1)
		case "wrong onboot":
			cfg = strings.Replace(cfg, `"onboot":0`, `"onboot":1`, 1)
		}
		data["/nodes/a/lxc/220/config"] = cfg
		if scenario == "wrong privileges" {
			data["/nodes/a/lxc/220/pending"] = strings.ReplaceAll(data["/nodes/a/lxc/220/pending"], `"unprivileged","value":1`, `"unprivileged","value":0`)
		}
		if scenario == "wrong memory" {
			data["/nodes/a/lxc/220/pending"] = strings.ReplaceAll(data["/nodes/a/lxc/220/pending"], "2048", "1024")
		}
		if n > 0 && scenario == "stale storage" {
			data["/nodes/a/storage"] = "[]"
		}
		if local {
			data["/nodes/a/storage"] = strings.TrimSuffix(data["/nodes/a/storage"], "]") + `,{"storage":"other","content":"vztmpl","type":"dir","active":1,"enabled":1,"avail":34359738368}]`
			data["/nodes/a/storage/other/content"] = "[]"
		}
		if n > 0 {
			data["/nodes/a/storage/ssd/content"] = fmt.Sprintf(`[{"volid":%q,"size":1024}]`, image)
			if scenario == "local changed" && path == "/nodes/a/storage/ssd/content" {
				data[path] = fmt.Sprintf(`[{"volid":%q,"size":1024,"ctime":%d}]`, image, lookups.Add(1))
			}
			if scenario == "empty download" || scenario == "local empty" {
				data["/nodes/a/storage/ssd/content"] = fmt.Sprintf(`[{"volid":%q,"size":0}]`, image)
			}
		}
		if scenario == "ambiguous" {
			data["/nodes/a/network"] = `[{"iface":"br0","type":"bridge","active":1},{"iface":"br1","type":"bridge","active":1}]`
		}
		if scenario == "start" {
			data["/cluster/resources"] = `[{"type":"lxc","vmid":220,"node":"a","pool":"lab","status":"unknown"}]`
		}
		if scenario == "inventory lag" && n == 2 && path == "/cluster/resources" && lag.Add(1) <= 5 {
			data[path] = "[]"
		}
		if scenario == "wrong guest" {
			data["/nodes/a/lxc/220/status/current"] = `{"vmid":220,"name":"other","status":"stopped"}`
		}
		if scenario == "conflict" && path == "/cluster/nextid" {
			http.Error(w, "conflict", 400)
			return
		}
		if r.Method == "POST" {
			writes.Add(1)
			n++
			if n > 3 || path != []string{"", "/nodes/a/aplinfo", "/nodes/a/lxc", "/nodes/a/lxc/220/status/start"}[n] {
				t.Errorf("unexpected write %d %s", n, path)
				w.WriteHeader(400)
				return
			}
			if n == 2 {
				checkCreateForm(t, r, image, local)
			}
			if n == 1 {
				if err := r.ParseForm(); err != nil || r.Form.Get("storage") != "ssd" || r.Form.Get("template") != debianImage {
					t.Error("wrong catalogue download request")
				}
			}
		}
		if r.Method == "POST" || strings.HasPrefix(path, "/nodes/a/tasks/") {
			kind, id := "vzcreate", "220"
			if n == 1 {
				kind, id = "download", debianImage
			} else if n == 3 {
				kind = "vzstart"
			}
			task := fmt.Sprintf("UPID:a:00000001:00000002:67000000:%s:%s:test@pve!id:", kind, id)
			if r.Method == "POST" {
				fmt.Fprintf(w, `{"data":%q}`, task)
				return
			}
			if scenario == "timeout" && n == 2 {
				<-r.Context().Done()
				return
			}
			fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":%q,"type":%q,"user":"test@pve","status":"stopped","exitstatus":"OK"}}`, task, id, kind)
			return
		}
		raw, ok := data[path]
		if !ok || r.Method != "GET" {
			t.Errorf("unexpected %s %s", r.Method, path)
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `{"data":%s}`, raw)
	}))
}

func checkCreateForm(t *testing.T, r *http.Request, image string, local bool) {
	t.Helper()

	if err := r.ParseForm(); err != nil {
		t.Error(err)
	}
	want := map[string]string{"vmid": "220", "hostname": "demo", "pool": "lab", "ostemplate": image, "rootfs": "ssd:8", "cores": "2", "memory": "2048", "net0": "bridge=vmbr0,ip=dhcp,name=eth0"}
	if local {
		want["net0"] = "bridge=vmbr0,ip=192.0.2.10/24,name=eth0"
		want["ssh-public-keys"] = testPublicKey
	}
	for k, v := range want {
		if r.Form.Get(k) != v {
			t.Errorf("%s expected %q, got %q", k, v, r.Form.Get(k))
		}
	}
}

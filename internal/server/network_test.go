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

const oldNet = "name=eth0,bridge=vmbr0,ip=192.0.2.2/24,gw=192.0.2.1,ip6=auto,hwaddr=02:AB:00:00:00:01,tag=7,mtu=1500,firewall=1,rate=4,trunks=10;20,link_down=0"

func TestNetwork(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	const patch = `{"id":"net0","firewall":false,"rate":0}`
	const add = `{"id":"net1","bridge":"vmbr1","ip":"dhcp","ip6":"2001:db8::2/64","gw6":"2001:db8::1","tag":15,"mtu":1400,"mac":"02:00:00:00:00:02","rate":1.5,"firewall":true}`
	const remove = `{"id":"net0"}`
	for _, tc := range []struct {
		name, action, networks, status string
		writes                         int32
	}{
		{"list", "list", "", "completed", 0},
		{"batch", "update", patch + `,{"id":"net1","tag":18}`, "completed", 1},
		{"existing pending", "update", patch, "preview", 0},
		{"no bridge source", "remove", remove, "", 0},
		{"empty bridges", "remove", remove, "", 0},
		{"multicast", "update", `{"id":"net0","mac":"01:00:5e:00:00:01"}`, "", 0},
		{"duplicate mac", "add", `{"id":"net1","bridge":"vmbr1","mac":"02:ab:00:00:00:01"}`, "", 0},
		{"same mac", "update", `{"id":"net0","mac":"02:ab:00:00:00:01"}`, "", 0},
		{"unexpected option", "update", patch, "partial", 1},
		{"add", "add", add, "completed", 1},
		{"patch", "update", patch, "completed", 1},
		{"pending", "update", patch, "completed", 1},
		{"pending delete", "remove", remove, "completed", 1},
		{"remove", "remove", remove, "completed", 1},
		{"decline", "update", patch, "", 0},
		{"approve", "update", patch, "completed", 1},
		{"preview", "remove", remove, "preview", 0},
		{"denied bridge", "update", `{"id":"net0","bridge":"hidden"}`, "", 0},
		{"inactive", "add", `{"id":"net1","bridge":"offline"}`, "", 0},
		{"denied source", "update", patch, "", 0},
		{"missing", "update", `{"id":"net2","tag":2}`, "", 0},
		{"exists", "add", `{"id":"net0","bridge":"vmbr1"}`, "", 0},
		{"no bridge", "add", `{"id":"net1"}`, "", 0},
		{"duplicate name", "add", `{"id":"net1","bridge":"vmbr0","name":"eth0"}`, "", 0},
		{"duplicate", "update", patch + "," + patch, "", 0},
		{"invalid delete", "remove", patch, "", 0},
		{"unchanged", "update", remove, "", 0},
		{"readback lost", "update", patch, "partial", 1},
		{"bad vlan", "update", `{"id":"net0","tag":0}`, "", 0},
		{"bad ip", "update", `{"id":"net0","ip":"::1/128"}`, "", 0},
		{"bad gw", "update", `{"id":"net0","gw6":"192.0.2.1"}`, "", 0},
		{"bad mac", "update", `{"id":"net0","mac":"invalid"}`, "", 0},
		{"bad rate", "update", `{"id":"net0","rate":-1}`, "", 0},
		{"bad mtu", "update", `{"id":"net0","mtu":32}`, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var writes, prompts atomic.Int32
			srv := netFixture(t, tc.name, &writes)
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Bridges: policy.Allowlist{"vmbr0", "vmbr1", "offline"}})
			if tc.name == "empty bridges" {
				c.Bridges = policy.Allowlist{}
			}
			cfg := config{Mode: "full", Connections: map[string]connection{"lab": c}}
			if tc.name == "decline" || tc.name == "approve" || tc.name == "preview" {
				cfg.Mode = "safe"
			}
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
				if writes.Load() != 0 || !strings.Contains(r.Params.Message, "net0") || !strings.Contains(r.Params.Message, "firewall") {
					t.Error("missing network change in prompt")
				}
				if tc.name == "approve" {
					return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
				}
				return &mcp.ElicitResult{Action: "decline"}, nil
			}}, nil)
			args := map[string]any{"action": tc.action, "id": 220}
			if tc.networks != "" {
				args["networks"] = json.RawMessage("[" + tc.networks + "]")
			}
			if tc.status == "preview" {
				args["dry_run"] = true
			}
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_network", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(result.StructuredContent)
			var out struct {
				Status   string
				Networks []network
				Pending  []network `json:"pending_networks"`
				Removed  []string  `json:"pending_network_removals"`
				Restart  bool      `json:"restart_required"`
				Approval bool      `json:"approval_required"`
			}
			var wantPrompts int32
			if tc.name == "decline" || tc.name == "approve" {
				wantPrompts = 1
			}
			if json.Unmarshal(raw, &out) != nil || out.Status != tc.status || result.IsError != (tc.status == "" || tc.status == "partial") || writes.Load() != tc.writes || prompts.Load() != wantPrompts || strings.Contains(string(raw), "hidden") || strings.Contains(string(raw), "trunks") {
				t.Fatalf("writes=%d prompts=%d result=%s", writes.Load(), prompts.Load(), raw)
			}
			switch tc.name {
			case "pending":
				if !out.Restart || len(out.Pending) != 1 || out.Pending[0].Firewall == nil || *out.Pending[0].Firewall {
					t.Fatal(string(raw))
				}
			case "pending delete":
				if !out.Restart || strings.Join(out.Removed, ",") != "net0" {
					t.Fatal(string(raw))
				}
			case "list", "patch":
				if len(out.Networks) != 1 || out.Networks[0].IP != "192.0.2.2/24" {
					t.Fatal(string(raw))
				}
			case "existing pending":
				if !strings.Contains(string(raw), "vmbr1") {
					t.Fatal("preview omitted pending bridge")
				}
			case "preview":
				if !out.Approval {
					t.Error("missing approval")
				}
			case "remove":
				if len(out.Networks) != 0 {
					t.Fatal(string(raw))
				}
			}
		})
	}
}

func netFixture(t *testing.T, scenario string, writes *atomic.Int32) *httptest.Server {
	const base = "/nodes/a/lxc/220"
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != "GET" {
			writes.Add(1)
			count := 2
			if scenario == "batch" {
				count = 3
			}
			if r.Method != "PUT" || path != base+"/config" || r.ParseForm() != nil || r.Form.Get("digest") != "d" || len(r.Form) != count {
				t.Errorf("unexpected write %v", r.Form)
			}
			switch scenario {
			case "remove", "pending delete":
				if r.Form.Get("delete") != "net0" {
					t.Error(r.Form)
				}
			case "add":
				if spec := r.Form.Get("net1"); property(spec, "ip6") != "2001:db8::2/64" || property(spec, "gw6") != "2001:db8::1" || property(spec, "mtu") != "1400" || property(spec, "rate") != "1.5" || property(spec, "tag") != "15" || property(spec, "hwaddr") != "02:00:00:00:00:02" || property(spec, "firewall") != "1" {
					t.Error(r.Form)
				}
			default:
				if scenario == "batch" && (property(r.Form.Get("net1"), "tag") != "18" || property(r.Form.Get("net1"), "bridge") != "vmbr1") {
					t.Error("lost pending bridge or tag")
				}
				for part := range strings.SplitSeq(oldNet, ",") {
					key, v, _ := strings.Cut(part, "=")
					if key == "firewall" || key == "rate" {
						v = "0"
					}
					if !strings.EqualFold(property(r.Form.Get("net0"), key), v) {
						t.Errorf("lost %s: %v", key, r.Form)
					}
				}
			}
			fmt.Fprint(w, `{"data":null}`)
			return
		}
		switch path {
		case "/cluster/resources":
			fmt.Fprint(w, `{"data":[{"type":"lxc","vmid":220,"name":"demo","node":"a","status":"running"}]}`)
		case base + "/status/current":
			fmt.Fprint(w, `{"data":{"vmid":220,"name":"demo","status":"running"}}`)
		case "/nodes/a/network":
			fmt.Fprint(w, `{"data":[{"iface":"vmbr0","type":"bridge","active":1},{"iface":"vmbr1","type":"OVSBridge","active":1},{"iface":"offline","type":"bridge","active":0},{"iface":"hidden","type":"bridge","active":1}]}`)
		case base + "/pending":
			fmt.Fprint(w, `{"data":[]}`)
		case base + "/config":
			cfg := map[string]any{"digest": "d", "hostname": "demo", "cores": 2, "unprivileged": 1, "rootfs": "ssd:root,size=8G", "net0": oldNet}
			if scenario == "list" {
				cfg["mp0"] = "/host,mp=/data"
			}
			if scenario == "batch" {
				cfg["net1"] = "name=eth1,bridge=vmbr0,ip=dhcp"
				if r.URL.Query().Get("current") == "" {
					cfg["net1"] = "name=eth1,bridge=vmbr1,ip=dhcp"
					if writes.Load() > 0 {
						cfg["net1"] = "name=eth1,bridge=vmbr1,ip=dhcp,tag=18"
					}
				}
			}
			if scenario == "existing pending" && r.URL.Query().Get("current") == "" {
				cfg["net0"] = strings.Replace(oldNet, "vmbr0", "vmbr1", 1)
			}
			if scenario == "no bridge source" || scenario == "empty bridges" {
				cfg["net0"] = "name=eth0,ip=dhcp"
			}
			if scenario == "denied source" || scenario == "list" {
				cfg["net3"] = "name=eth3,bridge=hidden,ip=dhcp"
			}
			if writes.Load() > 0 && (!strings.HasPrefix(scenario, "pending") || r.URL.Query().Get("current") == "") {
				switch scenario {
				case "add":
					cfg["net1"] = "name=eth1,bridge=vmbr1,ip=dhcp,ip6=2001:db8::2/64,gw6=2001:db8::1,tag=15,mtu=1400,hwaddr=02:00:00:00:00:02,rate=1.5,firewall=1"
				case "remove", "pending delete":
					delete(cfg, "net0")
				case "readback lost":
					cfg["net0"] = "name=eth0,bridge=vmbr0,firewall=0,rate=0"
				default:
					cfg["net0"] = strings.Replace(oldNet, "firewall=1,rate=4", "rate=0,firewall=0", 1)
				}
			}
			if writes.Load() > 0 && scenario == "unexpected option" {
				cfg["net0"] = cfg["net0"].(string) + ",host-managed=1"
			}
			json.NewEncoder(w).Encode(map[string]any{"data": cfg})
		default:
			t.Errorf("unexpected request %s", path)
			w.WriteHeader(400)
		}
	}))
}

func TestNetworkProperties(t *testing.T) {
	for _, spec := range []string{"", "bridge=vmbr0,bridge=other", "name=eth0,invalid", "name="} {
		if _, err := netProperties(spec); err == nil {
			t.Errorf("accepted %q", spec)
		}
	}
	for _, n := range []network{{ID: "net32"}, {ID: "net01"}, {ID: "net0", Tag: new(4095)}, {ID: "net0", MTU: new(0)}, {ID: "net0", MAC: "01:00:5e:00:00:01"}} {
		if _, _, err := resolveNetworks([]network{n}, []string{"vmbr0"}); err == nil {
			t.Errorf("accepted %+v", n)
		}
	}
}

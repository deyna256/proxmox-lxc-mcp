//go:build release

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Both clients use the same local, simulated Proxmox responses. No client
// receives a real credential or a path to the operator's configuration.
func TestRelease(t *testing.T) {
	inspector, err := exec.LookPath("mcp-inspector")
	if err != nil {
		t.Fatal("install MCP Inspector CLI on PATH")
	}
	binary := buildServer(t)
	var starts atomic.Int32
	upstream := releaseFixture(t, &starts)
	defer upstream.Close()
	base := fmt.Sprintf("mode: full\nconnections: {lab: {url: %q, ca_file: %q, token: test@pve!id=secret}}\n", upstream.URL, testCA(t, upstream))
	path := configFile(t, base)
	cfg, err := loadConfig(configFile(t, base+fmt.Sprintf("transport: http\nhttp: {clients: {writer: {token: %s, mode: full}}}\n", writerKey)))
	if err != nil {
		t.Fatal(err)
	}
	handler, cleanup, err := httpHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	srv := httptest.NewServer(handler)
	defer srv.Close()
	endpoint := srv.URL + "/mcp"
	entries := map[string]any{
		"stdio": map[string]any{"command": binary, "args": []string{"serve", "--config", path}},
		"http":  map[string]any{"url": endpoint, "type": "http", "headers": map[string]string{"Authorization": "Bearer " + writerKey}},
	}
	raw, _ := json.Marshal(map[string]any{"mcpServers": entries})
	catalog := configFile(t, string(raw))
	cmd := exec.CommandContext(t.Context(), binary, "serve", "--config", path)
	cmd.Env = []string{}
	transports := map[string]mcp.Transport{
		"stdio": &mcp.CommandTransport{Command: cmd},
		"http":  &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: bearerTransport(writerKey)}, DisableStandaloneSSE: true},
	}
	for kind, transport := range transports {
		t.Run(kind+"/sdk", func(t *testing.T) {
			client := mcp.NewClient(&mcp.Implementation{Name: "release", Version: "1"}, nil)
			session, err := client.Connect(t.Context(), transport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			tools, err := session.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			exercise(t, &starts, tools.Tools, func(t *testing.T, tool string, args map[string]any) *mcp.CallToolResult {
				result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
				if err != nil {
					t.Fatal(err)
				}
				return result
			})
		})
		t.Run(kind+"/inspector", func(t *testing.T) {
			run := func(t *testing.T, dst any, args ...string) {
				t.Helper()
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, inspector, append([]string{"--cli", "--config", catalog, "--server", kind, "--method"}, args...)...)
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir()}
				data, err := cmd.Output()
				if err != nil {
					t.Fatalf("Inspector: %v %s", err, data)
				}
				if err := json.Unmarshal(data, dst); err != nil {
					t.Fatal(err)
				}
			}
			var list mcp.ListToolsResult
			run(t, &list, "tools/list")
			exercise(t, &starts, list.Tools, func(t *testing.T, tool string, args map[string]any) *mcp.CallToolResult {
				params := []string{"tools/call", "--tool-name", tool}
				for key, v := range args {
					params = append(params, "--tool-arg", fmt.Sprintf("%s=%v", key, v))
				}
				var result mcp.CallToolResult
				run(t, &result, params...)
				return &result
			})
		})
	}
}

func exercise(t *testing.T, starts *atomic.Int32, tools []*mcp.Tool, call func(*testing.T, string, map[string]any) *mcp.CallToolResult) {
	before := starts.Load()
	cases := map[string]map[string]any{
		"cluster_info": {}, "lxc_list": {}, "lxc_get": {"id": 220},
		"node_status": {"node": "a"}, "node_metrics": {"node": "a"},
		"lxc_status": {"id": 220}, "lxc_metrics": {"id": 220},
		"lxc_create":   {"hostname": "fresh", "node": "a", "os": "debian-13", "dry_run": true},
		"lxc_delete":   {"id": 220, "dry_run": true},
		"lxc_migrate":  {"id": 220, "target_node": "b", "dry_run": true},
		"lxc_update":   {"id": 220, "memory": 768, "dry_run": true},
		"lxc_power":    {"id": 220, "action": "start", "dry_run": true},
		"lxc_disk":     {"action": "list", "id": 220},
		"lxc_network":  {"action": "list", "id": 220},
		"lxc_snapshot": {"action": "list", "id": 220},
		"lxc_backup":   {"action": "list", "storage": "ssd", "node": "a"},
		"lxc_template": {"action": "list", "node": "a"},
		"task_get":     {"node": "a", "task_id": sampleTask},
	}
	if len(tools) != len(cases) {
		t.Fatalf("expected 18 tools, got %d", len(tools))
	}
	for _, tool := range tools {
		args, ok := cases[tool.Name]
		if !ok {
			t.Fatalf("unexpected or repeated tool %s", tool.Name)
		}
		delete(cases, tool.Name)
		t.Run(tool.Name, func(t *testing.T) {
			validate := func(schema, value any) {
				t.Helper()
				resolved := resolveSchema(t, schema)
				// Normalize SDK json.Number values to the validator's JSON representation.
				encoded, _ := json.Marshal(value)
				var decoded any
				if err := json.Unmarshal(encoded, &decoded); err != nil {
					t.Fatal(err)
				}
				if err := resolved.Validate(decoded); err != nil {
					t.Fatal(err)
				}
			}
			validate(tool.InputSchema, args)
			if tool.Name == "task_get" {
				start := call(t, "lxc_power", map[string]any{"action": "start", "id": 220, "wait": false})
				ref, ok := start.StructuredContent.(map[string]any)
				if !ok || start.IsError || ref["task_id"] != sampleTask || ref["status"] != "running" {
					t.Fatal("missing submitted task")
				}
			}
			result := call(t, tool.Name, args)
			if result.IsError {
				t.Fatalf("tool error: %v", result.Content[0].(*mcp.TextContent).Text)
			}
			validate(tool.OutputSchema, result.StructuredContent)
			want := "completed"
			if args["dry_run"] == true {
				want = "preview"
			}
			if got := result.StructuredContent.(map[string]any)["status"]; got != want {
				t.Fatalf("status %v, want %s", got, want)
			}
		})
	}
	if starts.Load() != before+1 {
		t.Fatal("expected exactly one submitted start")
	}
}

func releaseFixture(t *testing.T, starts *atomic.Int32) *httptest.Server {
	data := map[string]string{
		"/cluster/resources":              `[{"type":"lxc","vmid":220,"name":"demo","node":"a","status":"stopped"}]`,
		"/nodes/a/lxc/220/rrddata":        `[{"time":1700000000,"cpu":0.25,"mem":128,"maxmem":512,"disk":1024,"maxdisk":4096,"netin":1,"netout":2,"diskread":3,"diskwrite":4},{"time":1700000060}]`,
		"/cluster/nextid":                 `"221"`,
		"/nodes":                          `[{"node":"a","status":"online","maxcpu":4,"maxmem":8589934592,"mem":0},{"node":"b","status":"online","maxcpu":4,"maxmem":8589934592,"mem":0}]`,
		"/pools":                          `[]`,
		"/nodes/a/lxc/220/status/current": `{"vmid":220,"name":"demo","status":"stopped","ha":{"managed":0}}`,
		"/nodes/a/lxc/220/config":         `{"digest":"abc","hostname":"demo","memory":512,"cores":2,"unprivileged":1,"rootfs":"ssd:vol,size=8G"}`,
		"/nodes/a/lxc/220/pending":        `[]`,
		"/nodes/a/lxc/220/migrate":        `{"allowed-nodes":["b"],"running":false}`,
		"/nodes/a/lxc/220/snapshot":       `[{"name":"current","running":0,"digest":"abc"}]`,
	}
	for _, node := range []string{"/nodes/a", "/nodes/b"} {
		data[node+"/status"] = `{"cpu":0.25,"cpuinfo":{"cpus":4},"memory":{"used":1024,"total":4096},"rootfs":{"used":4096,"total":8192},"uptime":100}`
		data[node+"/rrddata"] = `[{"time":1700000000,"cpu":0,"memused":1024,"memtotal":4096,"rootused":4096,"roottotal":8192,"netin":1,"netout":2},{"time":1700000060}]`
		data[node+"/version"] = `{"version":"9.3.1"}`
		data[node+"/network"] = `[{"iface":"vmbr0","type":"bridge","active":1}]`
		data[node+"/storage"] = `[{"storage":"ssd","content":"rootdir,vztmpl,backup","type":"dir","active":1,"enabled":1,"avail":34359738368}]`
	}
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if path == "/nodes/a/lxc/220/status/start" && r.Method == "POST" {
			starts.Add(1)
			fmt.Fprintf(w, `{"data":%q}`, sampleTask)
			return
		}
		if r.Method != "GET" {
			t.Errorf("unexpected write %s", path)
			w.WriteHeader(400)
			return
		}
		switch path {
		case "/nodes/a/tasks/" + sampleTask + "/status":
			sendTask(w, "stopped", "OK")
			return
		case "/nodes/a/storage/ssd/content":
			if r.URL.Query().Get("vmid") == "220" {
				fmt.Fprint(w, `{"data":[{"volid":"ssd:vol","vmid":220,"size":8589934592}]}`)
			} else if r.URL.Query().Get("content") == "vztmpl" {
				fmt.Fprintf(w, `{"data":[{"volid":"ssd:vztmpl/%s","size":1024}]}`, debianImage)
			} else {
				fmt.Fprint(w, `{"data":[]}`)
			}
			return
		}
		raw, ok := data[path]
		if !ok {
			t.Errorf("unexpected request %s", path)
			w.WriteHeader(400)
			return
		}
		fmt.Fprintf(w, `{"data":%s}`, raw)
	}))
}

package server

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestClusterInfo(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	t.Run("inventory", checkInventory)
	t.Run("upstream failure", checkUpstreamFailure)
}

func checkInventory(t *testing.T) {
	data := map[string]string{
		"/nodes":             `[{"node":"hidden","status":"online"},{"node":"pve","status":"online","maxcpu":4,"maxmem":2048,"mem":512,"ssl_fingerprint":"hidden"}]`,
		"/nodes/pve/version": `{"version":"9.3.1"}`,
		"/nodes/pve/storage": `[{"storage":"ssd","content":"rootdir,vztmpl","type":"dir","active":1,"enabled":1,"avail":4096},{"storage":"hidden","active":1,"enabled":1},{"storage":"down","enabled":1,"active":0}]`,
		"/nodes/pve/network": `[{"iface":"vmbr0","type":"bridge","active":1},{"iface":"hidden","type":"bridge","active":1},{"iface":"eth0","type":"eth","active":1}]`,
		"/pools":             `[{"poolid":"lab","comment":"hidden"},{"poolid":"hidden"}]`,
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, ok := data[strings.TrimPrefix(r.URL.Path, "/api2/json")]
		if !ok || r.Method != "GET" || r.Header.Get("Authorization") != "PVEAPIToken=test@pve!id=secret" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"data":%s}`, raw)
	}))
	defer srv.Close()
	c := testConnection(t, srv, policy.Scope{Nodes: []string{"pve"}, Storages: []string{"ssd", "down"}, Bridges: []string{"vmbr0", "eth0"}, Pools: []string{"lab"}})
	cfg := config{Connections: map[string]connection{"lab": c, "other": c}, Presets: map[string]preset{"dev": {OS: "debian-13"}}}
	client := connect(t, cfg)
	for _, args := range []map[string]any{{}, {"connection": "missing"}, {"connection": "lab", "node": "hidden"}} {
		result := callInfo(t, client, args)
		if !result.IsError {
			t.Errorf("accepted %v", args)
		}
	}
	result := callInfo(t, client, map[string]any{"connection": "lab"})
	raw, _ := json.Marshal(result)
	if result.IsError || strings.Contains(string(raw), "hidden") || strings.Contains(string(raw), "secret") {
		t.Fatalf("unexpected result %s", raw)
	}
	var got inventory
	b, _ := json.Marshal(result.StructuredContent)
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Nodes) != 1 || len(got.Pools) != 1 || len(got.Presets) != 1 {
		t.Fatalf("inventory %s", b)
	}
	n := got.Nodes[0]
	if n.Name != "pve" || n.Version != "9.3.1" || n.Cores != 4 || len(n.Storages) != 1 || n.Storages[0].Available != 4096 || len(n.Bridges) != 1 || n.Bridges[0] != "vmbr0" || !n.Capabilities.RootFS {
		t.Fatalf("node %s", b)
	}
}

type testClient struct {
	*mcp.ClientSession
	outputs map[string]*jsonschema.Resolved
}

func connect(t *testing.T, cfg config) *testClient {
	t.Helper()
	srv, closeServer, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeServer)
	session := testSession(t, srv, nil, nil)
	tools, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	outputs := make(map[string]*jsonschema.Resolved)
	want := map[string]bool{"node_status": true, "node_metrics": true, "lxc_status": true, "lxc_metrics": true, "cluster_info": true, "lxc_list": true, "lxc_get": true, "task_get": true}
	writable := cfg.Mode == "safe" || cfg.Mode == "full"
	for tool, writeActions := range map[string][]string{
		"lxc_disk":     {"add", "resize", "move", "detach", "delete"},
		"lxc_snapshot": {"create", "rollback", "delete"},
		"lxc_template": {"download", "delete", "convert"},
		"lxc_backup":   {"create", "restore", "delete"},
		"lxc_network":  {"add", "update", "remove"},
		"lxc_power":    {"start", "shutdown", "stop", "restart"},
	} {
		if tool != "lxc_power" && !policy.Applies(cfg.DisabledTools, tool+".list") || tool == "lxc_template" && !policy.Applies(cfg.DisabledTools, tool+".available") {
			want[tool] = true
		}
		if writable {
			for _, action := range writeActions {
				if !policy.Applies(cfg.DisabledTools, tool+"."+action) {
					want[tool] = false
					break
				}
			}
		}
	}
	if writable {
		want["lxc_migrate"] = false
		want["lxc_update"] = false
		want["lxc_delete"] = false
		want["lxc_create"] = false
	}
	for _, name := range cfg.DisabledTools {
		delete(want, name)
	}
	for _, tool := range tools.Tools {
		if readOnly, ok := want[tool.Name]; !ok || tool.Annotations == nil || tool.Annotations.ReadOnlyHint != readOnly || tool.OutputSchema == nil {
			t.Fatalf("unexpected tool: %+v", tool)
		}
		outputs[tool.Name] = resolveSchema(t, tool.OutputSchema)
		delete(want, tool.Name)
	}
	if len(want) != 0 {
		t.Fatalf("missing tools: %v", want)
	}
	return &testClient{session, outputs}
}

func callInfo(t *testing.T, client *testClient, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "cluster_info", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func testConnection(t *testing.T, srv *httptest.Server, scope policy.Scope) connection {
	t.Helper()
	return connection{URL: testEndpoint(t, srv.URL), Token: "test@pve!id=secret", CAFile: testCA(t, srv), Scope: scope}
}

func testCA(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	return configFile(t, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
}

func checkUpstreamFailure(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "secret echoed by upstream", 403)
	}))
	defer srv.Close()
	for _, ca := range []string{"", testCA(t, srv)} {
		client := connect(t, config{Connections: map[string]connection{"lab": {URL: testEndpoint(t, srv.URL), Token: "test@pve!id=secret", CAFile: ca}}})
		result := callInfo(t, client, map[string]any{})
		raw, _ := json.Marshal(result)
		if !result.IsError || strings.Contains(string(raw), "secret") {
			t.Errorf("expected sanitized error: %s", raw)
		}
	}
	if requests.Load() != 1 {
		t.Errorf("only the trusted client should reach the HTTP handler, got %d calls", requests.Load())
	}
}

func testEndpoint(t *testing.T, raw string) endpoint {
	t.Helper()
	var e endpoint
	if err := e.UnmarshalText([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	return e
}

func testSession(t *testing.T, srv *mcp.Server, opts *mcp.ClientOptions, sessionOpts *mcp.ClientSessionOptions) *mcp.ClientSession {
	t.Helper()
	a, b := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(t.Context(), a, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, opts).Connect(t.Context(), b, sessionOpts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func resolveSchema(t *testing.T, data any) *jsonschema.Resolved {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var schema jsonschema.Schema
	if json.Unmarshal(raw, &schema) != nil || schema.Type != "object" {
		t.Fatal("missing object schema")
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

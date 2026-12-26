package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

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
	c := connection{URL: testEndpoint(t, srv.URL), Token: "test@pve!id=secret", CAFile: testCA(t, srv),
		Nodes: []string{"pve"}, Storages: []string{"ssd", "down"}, Bridges: []string{"vmbr0", "eth0"}, Pools: []string{"lab"}}
	cfg := config{Connections: map[string]connection{"lab": c, "other": c}, Presets: map[string]preset{"dev": {OS: "debian-13"}}}
	client := connect(t, cfg)
	tools, err := client.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "cluster_info" || tools.Tools[0].Annotations == nil || !tools.Tools[0].Annotations.ReadOnlyHint || tools.Tools[0].OutputSchema == nil {
		t.Fatalf("tool discovery: %+v, %v", tools, err)
	}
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

func connect(t *testing.T, cfg config) *mcp.ClientSession {
	t.Helper()
	srv, closeServer, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeServer)
	a, b := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(t.Context(), a, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func callInfo(t *testing.T, client *mcp.ClientSession, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "cluster_info", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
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

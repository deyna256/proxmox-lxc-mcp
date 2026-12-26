package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const readerKey = "reader_0123456789abcdefghijklmno123456789"
const writerKey = "writer_0123456789abcdefghijklmno123456789"

func TestHTTPConfig(t *testing.T) {
	t.Setenv("HTTP_READER", readerKey)
	const base = `transport: http
mode: safe
connections:
  lab:
    url: https://pve.example
    token: user@pve!id=secret
    nodes: [a,b]
    storages: [ssd]
    limits: {max_memory: 1024}
    protected_vmids: [220]
  other:
    url: https://other.example
    token: user@pve!id=other
disabled_tools: [lxc_delete]
confirm_actions: [lxc_create]
http:
  clients:
    reader:
      token: "${HTTP_READER}"
      connections: [lab]
      mode: full
      nodes: [a,c]
      storages: [other]
      pools: []
      limits: {max_memory: 4096, max_disk: 10}
      protected_vmids: [230]
      disabled_tools: [lxc_power.stop]
      confirm_actions: [lxc_power.start]
`
	cfg, err := loadConfig(configFile(t, base))
	if err != nil {
		t.Fatal(err)
	}
	scoped := cfg.forClient("reader", cfg.HTTP.Clients["reader"])
	c := scoped.Connections["lab"]
	if cfg.HTTP.Listen != "127.0.0.1:8080" || scoped.HTTP != nil || scoped.Mode != "safe" || len(scoped.Connections) != 1 ||
		!slices.Equal(c.Nodes, policy.Allowlist{"a"}) || !c.Storages.DeniesAll() || !c.Pools.DeniesAll() ||
		c.Limits != (policy.Limits{Memory: 1024, Disk: 10}) || !slices.Equal(c.Protected, []int64{220, 230}) ||
		!slices.Equal(scoped.DisabledTools, []string{"lxc_delete", "lxc_power.stop"}) ||
		!slices.Equal(scoped.ConfirmActions, []string{"lxc_create", "lxc_power.start"}) ||
		len(cfg.Connections) != 2 || len(cfg.Connections["lab"].Nodes) != 2 {
		t.Fatal("incorrect effective scope")
	}

	for _, bad := range []string{
		strings.Replace(base, "transport: http", "transport: stdio", 1),
		strings.Replace(base, "clients:", "listen: 0.0.0.0:8080\n  clients:", 1),
		strings.Replace(base, "clients:", "listen: '[::]:8080'\n  clients:", 1),
		strings.Replace(base, "clients:", "tls_key: test\n  clients:", 1),
		strings.Replace(base, "HTTP_READER", "MISSING_HTTP_TOKEN", 1),
		strings.Replace(base, "${HTTP_READER}", "weak", 1),
		strings.Replace(base, "${HTTP_READER}", readerKey+" with spaces", 1),
		strings.Replace(base, "id=secret", "id="+readerKey, 1),
		strings.Replace(base, "connections: [lab]", "connections: [hidden]", 1),
		strings.Replace(base, "mode: full", "mode: root", 1),
		base + "    duplicate:\n      token: " + readerKey + "\n",
	} {
		if _, err := loadConfig(configFile(t, bad)); err == nil || strings.Contains(err.Error(), readerKey) {
			t.Errorf("bad configuration accepted or disclosed: %v", err)
		}
	}
}

func TestHTTP(t *testing.T) {
	if !testing.Short() {
		t.Run("sessions", testHTTPSessions)
	}
	t.Run("headers", func(t *testing.T) {
		cfg, err := loadConfig(configFile(t, fmt.Sprintf("transport: http\nconnections: {lab: {url: https://pve.example, token: user@pve!id=secret}}\nhttp: {clients: {reader: {token: %s}}}\n", readerKey)))
		if err != nil {
			t.Fatal(err)
		}
		handler, closeServer, err := httpHandler(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer closeServer()
		for _, tc := range []struct {
			token, origin string
			status        int
		}{
			{"", "", 401}, {"wrong", "", 401}, {readerKey, "null", 403}, {readerKey, "https://other.invalid", 403},
		} {
			req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/mcp", nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			if tc.origin != "" {
				req.Header.Set("Origin", tc.origin)
			}
			res := httptest.NewRecorder()
			handler.ServeHTTP(res, req)
			if res.Code != tc.status {
				t.Errorf("status=%d want %d", res.Code, tc.status)
			}
		}
	})
}

type bearerTransport string

func (b bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func testHTTPSessions(t *testing.T) {
	var writes, checks atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "PVEAPIToken=test@pve!id=secret" {
			t.Error("wrong upstream identity")
		}
		w.Header().Set("Content-Type", "application/json")
		switch strings.TrimPrefix(r.URL.Path, "/api2/json") {
		case "/cluster/resources":
			fmt.Fprint(w, `{"data":[{"type":"lxc","vmid":220,"name":"demo","node":"a","status":"stopped"}]}`)
		case "/nodes/a/lxc/220/config":
			fmt.Fprint(w, `{"data":{"digest":"x","hostname":"demo","cores":2,"memory":512,"unprivileged":1,"rootfs":"ssd:root,size=8G"}}`)
		case "/nodes/a/lxc/220/status/current":
			fmt.Fprint(w, `{"data":{"vmid":220,"name":"demo","status":"stopped","ha":{"managed":0}}}`)
		case "/nodes/a/lxc/220/status/start":
			if r.Method != "POST" {
				t.Error("expected POST")
			}
			writes.Add(1)
			fmt.Fprintf(w, `{"data":%q}`, sampleTask)
		case "/nodes/a/tasks/" + sampleTask + "/status":
			checks.Add(1)
			sendTask(w, "stopped", "OK")
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(upstream.Close)
	cfg, err := loadConfig(configFile(t, fmt.Sprintf(`
transport: http
mode: full
connections:
  lab: {url: %q, ca_file: %q, token: test@pve!id=secret}
http:
  clients:
    reader: {token: %s}
    peer: {token: peer_0123456789abcdefghijklmno123456789, mode: full}
    writer: {token: %s, mode: safe, disabled_tools: [lxc_power.stop]}
`, upstream.URL, testCA(t, upstream), readerKey, writerKey)))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Audit.Destination = t.TempDir() + "/audit"
	handler, cleanup, err := httpHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cleanup)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	endpoint := srv.URL + "/mcp"
	connect := func(key string) *mcp.ClientSession {
		t.Helper()
		client := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: bearerTransport(key)}, DisableStandaloneSSE: true, MaxRetries: -1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		return session
	}
	reader, writer := connect(readerKey), connect(writerKey)
	req, err := http.NewRequestWithContext(t.Context(), "DELETE", endpoint, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Mcp-Session-Id", writer.ID())
	res, err := bearerTransport(readerKey).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("cross-client DELETE status %d", res.StatusCode)
	}
	for _, session := range []*mcp.ClientSession{reader, writer} {
		tools, err := session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		hasPower := slices.ContainsFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == "lxc_power" })
		hasTasks := slices.ContainsFunc(tools.Tools, func(tool *mcp.Tool) bool { return tool.Name == "task_get" })
		if hasPower != hasTasks || hasPower != (session == writer) {
			t.Fatal("incorrect power tool visibility")
		}
	}
	power := &mcp.CallToolParams{Name: "lxc_power", Arguments: map[string]any{"name": "demo", "action": "start", "wait": false}}
	if result, err := reader.CallTool(t.Context(), power); err == nil && !result.IsError {
		t.Fatal("reader could start guest")
	}
	stop := &mcp.CallToolParams{Name: "lxc_power", Arguments: map[string]any{"name": "demo", "action": "stop"}}
	if result, err := writer.CallTool(t.Context(), stop); err == nil && !result.IsError {
		t.Fatal("disabled action accepted")
	}
	if result, err := writer.CallTool(t.Context(), power); err != nil || result.IsError {
		t.Fatalf("writer: %v %+v", err, result)
	}
	task := &mcp.CallToolParams{Name: "task_get", Arguments: map[string]any{"node": "a", "task_id": sampleTask}}
	second := connect(writerKey)
	peer := connect("peer_0123456789abcdefghijklmno123456789")
	t.Run("concurrent", func(t *testing.T) {
		for name, session := range map[string]*mcp.ClientSession{"peer": peer, "writer": writer, "second": second} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				result, err := session.CallTool(t.Context(), task)
				if err != nil || result.IsError != (session == peer) {
					t.Errorf("task lookup: %v %+v", err, result)
				}
			})
		}
	})
	if writes.Load() != 1 || checks.Load() != 2 {
		t.Fatalf("writes=%d checks=%d", writes.Load(), checks.Load())
	}
	log, err := os.ReadFile(cfg.Audit.Destination)
	if err != nil || !strings.Contains(string(log), `"caller":"writer"`) || strings.Contains(string(log), writerKey) || strings.Contains(string(log), "secret") {
		t.Error("incorrect audit")
	}
}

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
	"time"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMonitoring(t *testing.T) {
	var reads atomic.Int32
	var mode atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected write: %s", r.Method)
		}
		var data string
		switch r.URL.Path {
		case "/api2/json/nodes":
			data = `[{"node":"a","status":"online"},{"node":"b","status":"online"},{"node":"hidden","status":"online"}]`
		case "/api2/json/cluster/resources":
			data = `[{"type":"lxc","vmid":220,"name":"dev","node":"a","pool":"lab","status":"running"},{"type":"lxc","vmid":221,"name":"dev","node":"b","pool":"lab","status":"running"},{"type":"lxc","vmid":222,"name":"private","node":"a","pool":"private","status":"running"}]`
		default:
			reads.Add(1)
			if mode.Load() == 1 {
				http.Error(w, "secret token body", 403)
				return
			}
			if mode.Load() == 2 {
				<-r.Context().Done()
				return
			}
			switch r.URL.Path {
			case "/api2/json/nodes/a/status":
				data = `{"cpu":0,"cpuinfo":{"cpus":8},"memory":{"used":12,"total":100},"rootfs":{"used":30,"total":200},"uptime":42,"secret":"hidden"}`
			case "/api2/json/nodes/a/lxc/220/status/current":
				data = `{"vmid":220,"name":"dev","status":"running","cpu":0.25,"cpus":2,"mem":12,"maxmem":100,"disk":30,"maxdisk":200,"netin":40,"netout":50,"diskread":60,"diskwrite":70,"uptime":42,"secret":"hidden"}`
			case "/api2/json/nodes/a/rrddata", "/api2/json/nodes/a/lxc/220/rrddata":
				if r.URL.Query().Get("timeframe") != "day" || r.URL.Query().Get("cf") != "AVERAGE" {
					t.Errorf("query: %s", r.URL.RawQuery)
				}
				data = `[{"time":1700000000,"cpu":0,"memused":12,"mem":12,"memtotal":100,"maxmem":100,"rootused":30,"roottotal":200,"disk":30,"maxdisk":200,"netin":4,"netout":5,"diskread":6,"diskwrite":7,"secret":99},{"time":1700000060,"cpu":null},{"time":1700000120,"cpu":0.5}]`
				switch mode.Load() {
				case 3:
					data = `[]`
				case 4:
					data = `[{"time":1.5}]`
				case 5:
					data = `[{"time":1,"cpu":"bad"}]`
				case 6:
					data = `null`
				case 7:
					data = `[{"time":2},{"time":1}]`
				case 8:
					data = `[{"time":1},{"time":1}]`
				case 9:
					data = `[{"time":1,"cpu":-1}]`
				}
			default:
				t.Errorf("unexpected path: %s", r.URL.Path)
				w.WriteHeader(404)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"data":%s}`, data)
	}))
	defer srv.Close()
	c := testConnection(t, srv, policy.Scope{Nodes: policy.Allowlist{"a", "b"}, Pools: policy.Allowlist{"lab"}, Protected: []int64{220}})
	cfg := config{Connections: map[string]connection{"lab": c}}
	s, closeServer, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeServer()
	client := testSession(t, s, nil, nil)
	listed, err := client.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tools := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		tools[tool.Name] = tool
	}
	call := func(tool, args string, fail bool) map[string]any {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(result.StructuredContent)
		text := fmt.Sprint(result.Content)
		for _, block := range result.Content {
			if b, ok := block.(*mcp.TextContent); ok {
				text = b.Text
			}
		}
		if strings.Contains(text, "secret") || strings.Contains(text, "hidden") || strings.Contains(text, "private") {
			t.Fatalf("leak: %s", text)
		}
		if result.IsError != fail {
			t.Fatalf("%s %s: %s", tool, args, text)
		}
		if fail {
			return nil
		}
		if string(raw) != text {
			t.Fatalf("wire disagreement %s vs %s", raw, text)
		}
		var out map[string]any
		if json.Unmarshal(raw, &out) != nil {
			t.Fatal(string(raw))
		}
		if err := resolveSchema(t, tools[tool].OutputSchema).Validate(out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, tool := range []string{"node_status", "node_metrics", "lxc_status", "lxc_metrics"} {
		if tools[tool] == nil {
			t.Fatalf("missing tool %s", tool)
		}
		if !tools[tool].Annotations.ReadOnlyHint {
			t.Fatalf("not readonly %s", tool)
		}
	}
	for _, tool := range []string{"node_status", "lxc_status"} {
		args := `{"node":"a"}`
		if tool == "lxc_status" {
			args = `{"id":220}`
		}
		out := call(tool, args, false)
		usage := out["usage"].(map[string]any)
		capacity := out["capacity"].(map[string]any)
		if usage["memory_bytes"] != float64(12) || capacity["memory_bytes"] != float64(100) || usage["root_disk_bytes"] != float64(30) || capacity["root_disk_bytes"] != float64(200) {
			t.Fatal(out)
		}
		if out["observed_at"] == nil || out["uptime_seconds"] != float64(42) {
			t.Fatal(out)
		}
		if tool == "node_status" && usage["cpu_fraction"] != float64(0) {
			t.Fatal(out)
		}
		mode.Store(1)
		call(tool, args, true)
		mode.Store(0)
	}
	for _, tool := range []string{"node_metrics", "lxc_metrics"} {
		args := `{"node":"a","limit":2}`
		if tool == "lxc_metrics" {
			args = `{"id":220,"limit":2}`
		}
		out := call(tool, args, false)
		rows := out["samples"].([]any)
		if len(rows) != 2 || out["total_samples"] != float64(3) || out["next_offset"] != float64(2) || out["timeframe"] != "day" || out["cf"] != "AVERAGE" {
			t.Fatal(out)
		}
		first := rows[0].(map[string]any)
		gap := rows[1].(map[string]any)
		if first["cpu_fraction"] != float64(0) || first["memory_used_bytes"] != float64(12) || first["network_in_bytes_per_second"] != float64(4) {
			t.Fatal(first)
		}
		if _, ok := gap["cpu_fraction"]; ok {
			t.Fatalf("gap filled: %v", gap)
		}
		for _, m := range []int32{1, 4, 5, 6, 7, 8, 9} {
			mode.Store(m)
			call(tool, args, true)
		}
		mode.Store(3)
		empty := call(tool, args, false)
		if len(empty["samples"].([]any)) != 0 {
			t.Fatal(empty)
		}
		mode.Store(0)
	}
	// Invalid and inaccessible targets must never reach status or RRD endpoints.
	for tool, args := range map[string][]string{
		"node_status":  {`{}`, `{"node":"hidden"}`, `{"node":"a","connection":"missing"}`, `{"node":"a","unknown":true}`},
		"node_metrics": {`{}`, `{"node":"hidden"}`, `{"node":"a","timeframe":"decade"}`, `{"node":"a","cf":"MIN"}`, `{"node":"a","limit":0}`, `{"node":"a","offset":-1}`},
		"lxc_status":   {`{}`, `{"id":0}`, `{"id":220.5}`, `{"id":220,"name":"dev"}`, `{"name":"dev"}`, `{"id":222}`, `{"id":220,"node":"hidden"}`},
		"lxc_metrics":  {`{"name":"dev"}`, `{"id":222}`, `{"id":220,"timeframe":"bad"}`, `{"id":220,"limit":201}`, `{"id":220,"cf":"MIN"}`},
	} {
		for _, args := range args {
			before := reads.Load()
			call(tool, args, true)
			if reads.Load() != before {
				t.Fatalf("target queried for invalid request: %s %s", tool, args)
			}
		}
	}
	// Network cancellation is propagated to all four endpoints without exposing errors.
	mode.Store(2)
	targetClient, err := openClient(c)
	if err != nil {
		t.Fatal(err)
	}
	defer targetClient.Close()
	tg := target{name: "lab", client: targetClient, gate: &writeGate{cfg: &cfg}}
	for _, tool := range []string{"node_status", "node_metrics", "lxc_status", "lxc_metrics"} {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		var e error
		switch tool {
		case "node_status":
			_, e = nodeStatus(ctx, tg, clusterArgs{Node: "a"})
		case "node_metrics":
			_, e = nodeMetrics(ctx, tg, nodeMetricsArgs{clusterArgs: clusterArgs{Node: "a"}})
		case "lxc_status":
			_, e = lxcStatus(ctx, tg, statusArgs{ID: new(int64(220))})
		case "lxc_metrics":
			_, e = lxcMetrics(ctx, tg, lxcMetricsArgs{statusArgs: statusArgs{ID: new(int64(220))}})
		}
		cancel()
		if e == nil {
			t.Fatalf("%s accepted timeout", tool)
		}
	}
}

func TestMonitoringAccess(t *testing.T) {
	var selected atomic.Int32
	var telemetry atomic.Int32
	makeUpstream := func(label string) *httptest.Server {
		return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var data string
			switch r.URL.Path {
			case "/api2/json/nodes":
				data = `[{"node":"a","status":"online"}]`
			case "/api2/json/cluster/resources":
				data = `[{"type":"lxc","node":"a","pool":"lab","vmid":220,"name":"dev","status":"running"}]`
			case "/api2/json/nodes/a/status":
				telemetry.Add(1)
				data = `{"cpu":0}`
			case "/api2/json/nodes/a/lxc/220/status/current":
				telemetry.Add(1)
				data = `{"vmid":220,"status":"stopped"}`
			case "/api2/json/nodes/a/rrddata", "/api2/json/nodes/a/lxc/220/rrddata":
				telemetry.Add(1)
				data = `[]`
			default:
				t.Errorf("unexpected endpoint %s", r.URL.Path)
				w.WriteHeader(404)
				return
			}
			if label == "other" {
				selected.Add(1)
			}
			fmt.Fprintf(w, `{"data":%s}`, data)
		}))
	}
	a, b := makeUpstream("lab"), makeUpstream("other")
	defer a.Close()
	defer b.Close()
	cfg := config{Mode: "full", Connections: map[string]connection{"lab": testConnection(t, a, policy.Scope{}), "other": testConnection(t, b, policy.Scope{})}}
	caller := cfg.forClient("reader", httpClient{Mode: "readonly", Connections: policy.Allowlist{"lab"}, Nodes: policy.Allowlist{"a"}, Pools: policy.Allowlist{"lab"}})
	srv, closeServer, err := newServer(caller)
	if err != nil {
		t.Fatal(err)
	}
	defer closeServer()
	client := testSession(t, srv, nil, nil)
	for _, tool := range []string{"node_status", "node_metrics", "lxc_status", "lxc_metrics"} {
		args := map[string]any{"connection": "other", "node": "a"}
		if strings.HasPrefix(tool, "lxc_") {
			args["id"] = 220
		}
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || !result.IsError {
			t.Fatalf("cross connection %s: %v", tool, err)
		}
	}
	if selected.Load() != 0 || telemetry.Load() != 0 {
		t.Fatal("queried inaccessible connection")
	}
	for _, tool := range []string{"node_status", "node_metrics", "lxc_status", "lxc_metrics"} {
		args := map[string]any{"node": "a"}
		if strings.HasPrefix(tool, "lxc_") {
			args["id"] = 220
		}
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || result.IsError {
			t.Fatalf("readonly %s: %v %v", tool, err, result)
		}
	}
	if selected.Load() != 0 || telemetry.Load() != 4 {
		t.Fatal("wrong connection or call count")
	}
	// Explicit deny-all lists and disabled tools retain their meaning for direct calls.
	for _, restriction := range []string{"nodes", "pools", "disabled"} {
		t.Run(restriction, func(t *testing.T) {
			cc := httpClient{Mode: "readonly", Connections: policy.Allowlist{"lab"}}
			switch restriction {
			case "nodes":
				cc.Nodes = policy.Allowlist{}
			case "pools":
				cc.Pools = policy.Allowlist{}
			case "disabled":
				cc.DisabledTools = []string{"node_status", "node_metrics", "lxc_status", "lxc_metrics"}
			}
			limited := cfg.forClient("reader", cc)
			srv, closeServer, err := newServer(limited)
			if err != nil {
				t.Fatal(err)
			}
			defer closeServer()
			session := testSession(t, srv, nil, nil)
			for _, tool := range []string{"node_status", "node_metrics", "lxc_status", "lxc_metrics"} {
				if restriction == "pools" && strings.HasPrefix(tool, "node_") {
					continue
				}
				before := telemetry.Load()
				args := map[string]any{"node": "a"}
				if strings.HasPrefix(tool, "lxc_") {
					args["id"] = 220
				}
				result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
				if err == nil && !result.IsError {
					t.Fatalf("accepted denied %s", tool)
				}
				if telemetry.Load() != before {
					t.Fatalf("queried denied %s", tool)
				}
			}
		})
	}
	// Without connection selection, two visible connections must remain ambiguous.
	srv2, done, err := newServer(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	session := testSession(t, srv2, nil, nil)
	for _, tool := range []string{"node_status", "node_metrics", "lxc_status", "lxc_metrics"} {
		before := telemetry.Load()
		args := map[string]any{"node": "a"}
		if strings.HasPrefix(tool, "lxc_") {
			args["id"] = 220
		}
		result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || !result.IsError || telemetry.Load() != before {
			t.Fatalf("ambiguous connection %s", tool)
		}
	}
}

func TestMonitoringBounds(t *testing.T) {
	var content atomic.Value
	var timeframe, cf atomic.Value
	content.Store(`[]`)
	timeframe.Store("")
	cf.Store("")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api2/json/nodes":
			fmt.Fprint(w, `{"data":[{"node":"a","status":"online"}]}`)
		case "/api2/json/nodes/a/rrddata":
			timeframe.Store(r.URL.Query().Get("timeframe"))
			cf.Store(r.URL.Query().Get("cf"))
			fmt.Fprintf(w, `{"data":%s}`, content.Load())
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	cfg := config{Connections: map[string]connection{"lab": testConnection(t, srv, policy.Scope{})}}
	client := connect(t, cfg)
	invoke := func(args map[string]any, fail bool) map[string]any {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "node_metrics", Arguments: args})
		if err != nil || result.IsError != fail {
			t.Fatalf("%v: %v %v", args, result, err)
		}
		if fail {
			return nil
		}
		raw, _ := json.Marshal(result.StructuredContent)
		var out map[string]any
		json.Unmarshal(raw, &out)
		return out
	}
	var rows []map[string]any
	for i := range 1440 {
		rows = append(rows, map[string]any{"time": 1700000000 + 60*i, "cpu": 0})
	}
	raw, _ := json.Marshal(rows)
	content.Store(string(raw))
	out := invoke(map[string]any{}, false)
	if len(out["samples"].([]any)) != 200 || out["total_samples"] != float64(1440) || out["next_offset"] != float64(200) {
		t.Fatal(out)
	}
	for _, args := range []map[string]any{{"offset": 1400}, {"offset": 1440}, {"offset": 2000}, {"limit": 1, "offset": 1439}} {
		out := invoke(args, false)
		if out["next_offset"] != nil {
			t.Fatal(out)
		}
	}
	for _, period := range []string{"hour", "day", "week", "month", "year"} {
		invoke(map[string]any{"timeframe": period, "cf": "MAX"}, false)
		if timeframe.Load() != period || cf.Load() != "MAX" {
			t.Fatal("wrong upstream query")
		}
	}
	for i := 1440; i < 4097; i++ {
		rows = append(rows, map[string]any{"time": 1700000000 + 60*i})
	}
	raw, _ = json.Marshal(rows)
	content.Store(string(raw))
	invoke(map[string]any{}, true)
	content.Store(`[{"time":1,"unused":"` + strings.Repeat("x", 2<<20) + `"}]`)
	invoke(map[string]any{}, true)
}

func TestMonitoringStatusData(t *testing.T) {
	for _, tc := range []struct {
		name, tool, data string
		fail             bool
	}{
		{"node missing", "node_status", `{"cpu":null,"memory":{"used":0},"rootfs":{}}`, false},
		{"node malformed", "node_status", `{"memory":{"used":"invalid"}}`, true},
		{"node negative", "node_status", `{"cpu":-1}`, true},
		{"node null", "node_status", `null`, true},
		{"node empty", "node_status", `{}`, true},
		{"guest stopped", "lxc_status", `{"vmid":220,"status":"stopped","mem":null,"maxmem":512}`, false},
		{"guest wrong id", "lxc_status", `{"vmid":221,"status":"running"}`, true},
		{"guest fractional id", "lxc_status", `{"vmid":220.5,"status":"running"}`, true},
		{"guest wrong name", "lxc_status", `{"vmid":220,"name":"different","status":"running"}`, true},
		{"guest missing id", "lxc_status", `{"status":"running"}`, true},
		{"guest missing state", "lxc_status", `{"vmid":220}`, true},
		{"guest negative counter", "lxc_status", `{"vmid":220,"status":"running","netin":-1}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api2/json/nodes":
					fmt.Fprint(w, `{"data":[{"node":"a","status":"online"}]}`)
				case "/api2/json/cluster/resources":
					fmt.Fprint(w, `{"data":[{"type":"lxc","vmid":220,"node":"a","name":"dev","status":"running","maxmem":9999}]}`)
				case "/api2/json/nodes/a/status", "/api2/json/nodes/a/lxc/220/status/current":
					fmt.Fprintf(w, `{"data":%s}`, tc.data)
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			client := connect(t, config{Connections: map[string]connection{"lab": testConnection(t, srv, policy.Scope{})}})
			args := map[string]any{"node": "a"}
			if tc.tool == "lxc_status" {
				args["id"] = 220
			}
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tc.tool, Arguments: args})
			if err != nil || result.IsError != tc.fail {
				t.Fatalf("%v %v", result, err)
			}
			if tc.fail {
				return
			}
			raw, _ := json.Marshal(result.StructuredContent)
			var out map[string]any
			json.Unmarshal(raw, &out)
			usage := out["usage"].(map[string]any)
			capacity := out["capacity"].(map[string]any)
			if tc.tool == "node_status" {
				if usage["memory_bytes"] != float64(0) || usage["cpu_fraction"] != nil || capacity["memory_bytes"] != nil {
					t.Fatal(out)
				}
			} else {
				if usage["memory_bytes"] != nil || capacity["memory_bytes"] != float64(512) || out["power_state"] != "stopped" {
					t.Fatal(out)
				}
			}
		})
	}
}

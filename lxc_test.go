package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLXC(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("unexpected method %s", r.Method)
		}
		var data string
		switch r.URL.Path {
		case "/api2/json/cluster/resources":
			if r.URL.Query().Get("type") != "vm" {
				t.Error("expected VM inventory")
			}
			data = `[
   {"type":"lxc","vmid":305,"name":"dev","node":"b","pool":"lab","status":"running","tags":"blue;ci","maxcpu":4},
   {"type":"qemu","vmid":101,"name":"dev","node":"a","pool":"lab","status":"running"},
   {"type":"lxc","vmid":102,"name":"dev","node":"hidden","pool":"lab","status":"running"},
   {"type":"lxc","vmid":103,"name":"dev","node":"a","pool":"private","status":"running"},
   {"type":"lxc","vmid":104,"name":"dev","node":"a","status":"running"},
   {"type":"lxc","vmid":105,"name":"dev-old","node":"a","pool":"lab","status":"stopped","tags":"ci-old"},
   {"type":"lxc","vmid":"220","name":"dev","node":"a","pool":"lab","status":"running","tags":"ci;blue","maxmem":536870912,"maxcpu":2}
   ]`
		case "/api2/json/nodes/a/lxc/220/status/current":
			data = `{"vmid":220,"name":"dev","status":"stopped"}`
		case "/api2/json/nodes/a/lxc/220/pending":
			data = `[{"key":"memory","value":512,"pending":"1024"},{"key":"swap","value":"128","delete":2},{"key":"onboot","value":0,"pending":1},{"key":"password","value":"secret"},{"key":"description","pending":"secret"}]`
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"data":%s}`, data)
	}))
	defer srv.Close()
	c := connection{URL: testEndpoint(t, srv.URL), Token: "test@pve!id=secret", CAFile: testCA(t, srv), Nodes: allowlist{"a", "b"}, Pools: allowlist{"lab"}}
	client := connect(t, config{Connections: map[string]connection{"lab": c}})
	call := func(t *testing.T, tool, args string, wantError bool) map[string]any {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		if result.IsError != wantError || len(result.Content) != 1 {
			t.Fatalf("%s %s: %+v", tool, args, result.Content)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		for _, hidden := range []string{"secret", "hidden", "private"} {
			if strings.Contains(text, hidden) {
				t.Fatalf("disclosed restricted data: %s", text)
			}
		}
		if wantError {
			return map[string]any{"error": text}
		}
		var out map[string]any
		structured, err := json.Marshal(result.StructuredContent)
		if err != nil || json.Unmarshal([]byte(text), &out) != nil || text != string(structured) {
			t.Fatalf("mismatched results %s vs %#v", text, result.StructuredContent)
		}
		if err := client.outputs[tool].Validate(out); err != nil {
			t.Fatalf("%s output schema: %v", tool, err)
		}
		return out
	}
	t.Run("filter before paging", func(t *testing.T) {
		all := call(t, "lxc_list", `{}`, false)
		var ids []int
		for _, item := range all["items"].([]any) {
			ids = append(ids, int(item.(map[string]any)["id"].(float64)))
		}
		if !reflect.DeepEqual(ids, []int{105, 220, 305}) {
			t.Fatalf("visible ids: %v", ids)
		}
		page := call(t, "lxc_list", `{"name":"de*","tag":"ci","status":"running","pool":"lab","limit":1,"fields":["memory_bytes"]}`, false)
		items := page["items"].([]any)
		first := items[0].(map[string]any)
		if len(items) != 1 || first["id"] != 220.0 || first["memory_bytes"] != 536870912.0 || first["cores"] != nil || page["next_offset"] != 1.0 {
			t.Fatal(page)
		}
		last := call(t, "lxc_list", `{"tag":"ci","offset":1,"detail":"full"}`, false)
		if len(last["items"].([]any)) != 1 || last["items"].([]any)[0].(map[string]any)["id"] != 305.0 || last["next_offset"] != nil {
			t.Fatal(last)
		}
		for _, args := range []string{`{"node":"b","status":"stopped"}`, `{"name":"web*"}`, `{"pool":"other"}`, `{"offset":3}`, `{"tag":"c"}`} {
			if len(call(t, "lxc_list", args, false)["items"].([]any)) != 0 {
				t.Errorf("expected empty page for %s", args)
			}
		}
	})
	t.Run("lookup and pending changes", func(t *testing.T) {
		byID := call(t, "lxc_get", `{"id":220,"detail":"full"}`, false)
		byName := call(t, "lxc_get", `{"name":"dev","node":"a","detail":"full"}`, false)
		if !reflect.DeepEqual(byID, byName) || byID["container"].(map[string]any)["status"] != "stopped" {
			t.Fatal(byID, byName)
		}
		current := byID["current"].(map[string]any)
		pending := byID["pending"].(map[string]any)
		if byID["other_pending"] != true || current["memory"] != "512" || pending["memory"] != "1024" || current["onboot"] != "0" || byID["pending_delete"].([]any)[0] != "swap" {
			t.Fatal(byID)
		}
		selected := call(t, "lxc_get", `{"id":220,"fields":["pending"]}`, false)
		if selected["current"] != nil || selected["pending"] == nil || selected["pending_delete"] == nil {
			t.Fatal(selected)
		}
	})
	t.Run("reject ambiguous or invalid requests", func(t *testing.T) {
		message := call(t, "lxc_get", `{"name":"dev"}`, true)["error"].(string)
		if message != "ambiguous container, select an id or node: 220 on a, 305 on b" {
			t.Fatal(message)
		}
		for _, args := range []string{`{}`, `{"id":220,"name":"dev"}`, `{"id":102}`, `{"id":103}`, `{"id":104}`, `{"name":"dev*"}`, `{"id":0}`, `{"name":"dev","node":"b","connection":"other"}`} {
			call(t, "lxc_get", args, true)
		}
		for _, args := range []string{`{"limit":0}`, `{"limit":201}`, `{"offset":-1}`, `{"detail":"verbose"}`, `{"fields":["password"]}`} {
			call(t, "lxc_list", args, true)
		}
	})
}

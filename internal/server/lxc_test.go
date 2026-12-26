package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLXC(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	const (
		invalidInventoryID = 1
		invalidRuntimeID   = 2
	)
	var badID atomic.Int32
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
   {"type":"qemu","tags":["unexpected"],"vmid":101,"name":"dev","node":"a","pool":"lab","status":"running"},
   {"type":"lxc","vmid":102,"maxmem":{},"name":"dev","node":"hidden","pool":"lab","status":"running"},
   {"type":"lxc","vmid":103,"name":"dev","node":"a","pool":"private","status":"running"},
   {"type":"lxc","vmid":104,"name":"dev","node":"a","status":"running"},
   {"type":"lxc","vmid":105,"name":"dev-old","node":"a","pool":"lab","status":"stopped","tags":"ci-old"},
   {"type":"lxc","vmid":"220","name":"dev","node":"a","pool":"lab","status":"running","tags":"ci;blue","maxmem":536870912,"maxcpu":2}
   ]`
			if badID.Load() == invalidInventoryID {
				data = strings.Replace(data, `"vmid":"220"`, `"vmid":220.8`, 1)
			}
		case "/api2/json/nodes/a/lxc/220/status/current":
			data = `{"vmid":220,"name":"dev","status":"stopped","cpus":4,"maxmem":1073741824,"maxdisk":4096}`
			if badID.Load() == invalidRuntimeID {
				data = strings.Replace(data, "220", "220.8", 1)
			}
		case "/api2/json/nodes/a/lxc/220/pending":
			data = `[{"key":"memory","value":1024,"pending":"2048"},{"key":"swap","value":"128","delete":2},{"key":"onboot","value":0,"pending":1},{"key":"password","value":"secret"},{"key":"description","pending":"secret"}]`
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"data":%s}`, data)
	}))
	defer srv.Close()
	c := testConnection(t, srv, policy.Scope{Nodes: policy.Allowlist{"a", "b"}, Pools: policy.Allowlist{"lab"}})
	client := connect(t, config{Connections: map[string]connection{"lab": c}})
	call := func(t *testing.T, tool, args string, dst any) string {
		t.Helper()
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: json.RawMessage(args)})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Content) != 1 {
			t.Fatalf("expected one content block, got %d", len(result.Content))
		}
		block, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			t.Fatalf("unexpected content type %T", result.Content[0])
		}
		text := block.Text
		for _, hidden := range []string{"secret", "hidden", "private"} {
			if strings.Contains(text, hidden) {
				t.Fatalf("disclosed restricted data: %s", text)
			}
		}
		if result.IsError != (dst == nil) {
			t.Fatalf("%s %s: %s", tool, args, text)
		}
		if result.IsError {
			return text
		}
		structured, err := json.Marshal(result.StructuredContent)
		if err != nil || text != string(structured) {
			t.Fatalf("mismatched results %s vs %s", text, structured)
		}
		var doc any
		if err := json.Unmarshal(structured, &doc); err != nil {
			t.Fatal(err)
		}
		if err := client.outputs[tool].Validate(doc); err != nil {
			t.Fatalf("%s output schema: %v", tool, err)
		}
		if err := json.Unmarshal(structured, dst); err != nil {
			t.Fatal(err)
		}
		return ""
	}
	t.Run("filter before paging", func(t *testing.T) {
		list := func(args string) containerPage {
			t.Helper()
			var page containerPage
			call(t, "lxc_list", args, &page)
			return page
		}
		var ids []int64
		for _, item := range list(`{}`).Items {
			ids = append(ids, item.ID)
		}
		if !slices.Equal(ids, []int64{105, 220, 305}) {
			t.Fatalf("visible ids: %v", ids)
		}
		page := list(`{"name":"de*","tag":"ci","status":"running","pool":"lab","limit":1,"fields":["memory_bytes"]}`)
		if len(page.Items) != 1 || page.Items[0].ID != 220 || page.Items[0].Memory != 536870912 || page.Items[0].Cores != 0 || page.NextOffset != 1 {
			t.Fatal(page)
		}
		last := list(`{"tag":"ci","offset":1,"detail":"full"}`)
		if len(last.Items) != 1 || last.Items[0].ID != 305 || last.NextOffset != 0 || last.Items[0].Pool != "lab" {
			t.Fatal(last)
		}
		for _, args := range []string{`{"node":"b","status":"stopped"}`, `{"name":"web*"}`, `{"pool":"other"}`, `{"offset":3}`, `{"tag":"c"}`} {
			if len(list(args).Items) != 0 {
				t.Errorf("expected empty page for %s", args)
			}
		}
	})
	t.Run("lookup and pending changes", func(t *testing.T) {
		var byID, byName, selected, compact, identity containerDetails
		call(t, "lxc_get", `{"id":220}`, &compact)
		if compact.Current == nil || compact.Pending == nil || compact.Container.Pool != "" {
			t.Fatal(compact)
		}
		call(t, "lxc_get", `{"id":220,"fields":[]}`, &identity)
		if identity.Current != nil || identity.Pending != nil || identity.Container.ID != 220 || identity.Container.Memory != 0 {
			t.Fatal(identity)
		}
		call(t, "lxc_get", `{"id":220,"detail":"full"}`, &byID)
		call(t, "lxc_get", `{"name":"dev","node":"a","detail":"full"}`, &byName)
		if !reflect.DeepEqual(byID, byName) {
			t.Fatal(byID, byName)
		}
		c := byID.Container
		if c.Status != "stopped" || c.Cores != 4 || c.Memory != 1073741824 || c.Disk != 4096 {
			t.Fatalf("stale runtime values: %+v", c)
		}
		if !byID.OtherPending || byID.Current == nil || byID.Pending == nil || (*byID.Current)["memory"] != "1024" || (*byID.Pending)["memory"] != "2048" || (*byID.Current)["onboot"] != "0" || !slices.Equal(byID.PendingDelete, []string{"swap"}) {
			t.Fatal(byID)
		}
		call(t, "lxc_get", `{"id":220,"fields":["pending"]}`, &selected)
		if selected.Current != nil || selected.Pending == nil || selected.PendingDelete == nil || selected.Container.Cores != 0 {
			t.Fatal(selected)
		}
	})
	t.Run("reject fractional IDs", func(t *testing.T) {
		defer badID.Store(0)
		badID.Store(invalidInventoryID)
		if message := call(t, "lxc_list", `{}`, nil); !strings.Contains(message, "invalid container identity") {
			t.Fatal(message)
		}
		badID.Store(invalidRuntimeID)
		if message := call(t, "lxc_get", `{"id":220}`, nil); !strings.Contains(message, "verify runtime state") {
			t.Fatal(message)
		}
	})
	t.Run("reject ambiguous or invalid requests", func(t *testing.T) {
		message := call(t, "lxc_get", `{"name":"dev"}`, nil)
		if message != "ambiguous container, select an id or node: 220 on a, 305 on b" {
			t.Fatal(message)
		}
		for _, args := range []string{`{}`, `{"id":220,"name":"dev"}`, `{"id":102}`, `{"id":103}`, `{"id":104}`, `{"name":"dev*"}`, `{"id":0}`, `{"name":"dev","node":"b","connection":"other"}`} {
			call(t, "lxc_get", args, nil)
		}
		for _, args := range []string{`{"limit":0}`, `{"limit":201}`, `{"offset":-1}`, `{"detail":"verbose"}`, `{"fields":["current"]}`, `{"fields":["pending"]}`, `{"fields":["password"]}`} {
			call(t, "lxc_list", args, nil)
		}
	})
}

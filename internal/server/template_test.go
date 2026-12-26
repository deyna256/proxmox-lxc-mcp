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

func TestTemplate(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	const download = `"action":"download","image":"debian-13","storage":"local"`
	const remove = `"action":"delete","image":"local:vztmpl/` + debianImage + `","storage":"local"`
	const convert = `"action":"convert","id":220`
	for _, tc := range []struct {
		name, args, status string
		writes, prompts    int32
	}{
		{"list", `"action":"list"`, "completed", 0, 0},
		{"page", `"action":"list","limit":1,"offset":1`, "completed", 0, 0},
		{"available", `"action":"available"`, "completed", 0, 0},
		{"no wait", download + `,"wait":false`, "running", 1, 0},
		{"wrong storage response", download, "", 0, 0},
		{"metadata missing", remove, "", 0, 0},
		{"malformed deletion", remove, "partial", 1, 1},
		{"null delayed", convert, "completed", 1, 1},
		{"null timeout", convert + `,"timeout":1`, "unknown", 1, 1},
		{"null no wait", convert + `,"wait":false`, "running", 1, 1},
		{"download", download, "completed", 1, 0},
		{"preview", download + `,"dry_run":true`, "preview", 0, 0},
		{"duplicate", download, "", 0, 0},
		{"third party", download, "", 0, 0},
		{"missing download", download, "partial", 1, 0},
		{"delete", remove, "completed", 1, 1},
		{"still present", remove, "partial", 1, 1},
		{"stale", remove, "", 0, 1},
		{"alias delete", `"action":"delete","storage":"local","image":"debian-13"`, "", 0, 0},
		{"other store", strings.Replace(remove, "local:vztmpl", "other:vztmpl", 1), "", 0, 0},
		{"wrong type", strings.Replace(remove, "vztmpl", "backup", 1), "", 0, 0},
		{"running", convert, "", 0, 0},
		{"dependency", convert, "", 0, 0},
		{"protected", convert, "", 0, 0},
		{"cancel", convert, "", 0, 1},
		{"convert", convert, "completed", 1, 1},
		{"not converted", convert, "partial", 1, 1},
		{"wrong config", convert, "partial", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args map[string]any
			if err := json.Unmarshal([]byte("{"+tc.args+"}"), &args); err != nil {
				t.Fatal(err)
			}
			var writes, prompts atomic.Int32
			srv := templateFixture(t, tc.name, args["action"].(string), &writes, &prompts)
			defer srv.Close()
			c := testConnection(t, srv, policy.Scope{Pools: policy.Allowlist{"lab"}, Storages: policy.Allowlist{"local"}, Limits: policy.Limits{Memory: 1024}})
			cfg := config{Mode: "safe", Connections: map[string]connection{"lab": c}}
			if tc.name == "list" || tc.name == "available" {
				cfg.Mode = "readonly"
			}
			server, closeServer, err := newServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer closeServer()
			session := testSession(t, server, &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				prompts.Add(1)
				want := debianImage
				if args["action"] == "convert" {
					want = "cannot start"
				}
				if writes.Load() != 0 || !strings.Contains(r.Params.Message, want) || strings.Contains(r.Params.Message, "VMID 0") {
					t.Errorf("invalid prompt %q", r.Params.Message)
				}
				if tc.name == "cancel" {
					return &mcp.ElicitResult{Action: "cancel"}, nil
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
			}}, nil)
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_template", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(result.StructuredContent)
			var out struct {
				Status, Image, Code string
				TaskID              string `json:"task_id"`
				ID                  int64
				Items               []struct {
					Source, Image string
					ID            int64
				}
			}
			if json.Unmarshal(raw, &out) != nil || out.Status != tc.status || writes.Load() != tc.writes || prompts.Load() != tc.prompts || result.IsError != (tc.status == "" || tc.status == "partial" || tc.status == "unknown") || strings.Contains(string(raw), "private") {
				t.Fatalf("writes=%d prompts=%d result=%s %v", writes.Load(), prompts.Load(), raw, result.Content)
			}
			if tc.name == "delete" {
				for _, store := range []string{"local", "other"} {
					task := strings.Replace(out.TaskID, ":local:", ":"+store+":", 1)
					poll, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "task_get", Arguments: map[string]string{"node": "a", "task_id": task}})
					if err != nil || poll.IsError != (store == "other") {
						t.Fatalf("store=%s poll=%v err=%v", store, poll, err)
					}
				}
			}
			switch tc.name {
			case "list":
				if len(out.Items) != 2 || out.Items[0].Source != "image" || out.Items[0].Image != "local:vztmpl/"+debianImage || out.Items[1].Source != "template" || out.Items[1].ID != 220 {
					t.Fatal(string(raw))
				}
			case "page":
				if len(out.Items) != 1 || out.Items[0].ID != 220 {
					t.Fatal(string(raw))
				}
			case "available":
				if len(out.Items) != 1 || out.Items[0].Image != debianImage {
					t.Fatal(string(raw))
				}
			case "download", "delete", "preview", "no wait", "missing download", "malformed deletion":
				if out.Image != "local:vztmpl/"+debianImage || strings.Contains(string(raw), `"id":0`) {
					t.Fatal(string(raw))
				}
			case "null timeout":
				if out.Code != "verification_pending" || out.TaskID != "" {
					t.Fatal(string(raw))
				}
			case "not converted":
				if out.Code != "verification_failed" {
					t.Fatal(string(raw))
				}
			case "convert":
				if out.ID != 220 || !strings.Contains(string(raw), "vztemplate") {
					t.Fatal(string(raw))
				}
			}
		})
	}
}

func templateFixture(t *testing.T, scenario, action string, writes, prompts *atomic.Int32) *httptest.Server {
	const prefix = "/nodes/a"
	const base = prefix + "/lxc/220"
	const local = prefix + "/storage/local/content"
	const image = "local:vztmpl/" + debianImage
	kind, id, path, method := "vztemplate", "220", base+"/template", "POST"
	switch action {
	case "download":
		kind, id, path = "download", debianImage, prefix+"/aplinfo"
	case "delete":
		kind, id, path, method = "imgdel", "local", local+"/"+image, "DELETE"
	}
	task := "UPID:a:00000001:00000002:67000000:" + kind + ":" + id + ":test@pve!id:"
	var checks atomic.Int32
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != "GET" {
			writes.Add(1)
			if r.Method != method || route != path || r.ParseForm() != nil {
				t.Errorf("unexpected mutation %s %s", r.Method, route)
			}
			if action == "download" && (r.Form.Get("storage") != "local" || r.Form.Get("template") != debianImage) {
				t.Errorf("bad download %v", r.Form)
			}
			if strings.HasPrefix(scenario, "null ") {
				fmt.Fprint(w, `{"data":null}`)
				return
			}
			fmt.Fprintf(w, `{"data":%q}`, task)
			return
		}
		changed := writes.Load() > 0
		converted := scenario == "list" || scenario == "page" || changed && scenario != "not converted"
		if changed && strings.HasPrefix(scenario, "null ") {
			if route == "/cluster/resources" {
				checks.Add(1)
			}
			converted = scenario == "null delayed" && checks.Load() > 1
		}
		status := "stopped"
		if scenario == "running" {
			status = "running"
		}
		switch route {
		case "/cluster/resources":
			fmt.Fprintf(w, `{"data":[{"type":"lxc","vmid":220,"name":"demo","node":"a","pool":"lab","status":%q,"template":%t},{"type":"lxc","vmid":230,"name":"private","node":"a","pool":"other","template":1}]}`, status, converted)
		case "/nodes":
			fmt.Fprint(w, `{"data":[{"node":"a","status":"online","maxcpu":4}]}`)
		case prefix + "/storage":
			fmt.Fprint(w, `{"data":[{"storage":"local","content":"rootdir,vztmpl","active":1,"enabled":1,"avail":34359738368}]}`)
		case local:
			if r.URL.Query().Get("content") != "vztmpl" {
				t.Error("wrong content")
			}
			if scenario == "metadata missing" {
				fmt.Fprintf(w, `{"data":[{"volid":%q}]}`, image)
				return
			}
			if scenario == "wrong storage response" || scenario == "malformed deletion" && changed {
				fmt.Fprintf(w, `{"data":[{"volid":%q}]}`, "other:vztmpl/"+debianImage)
				return
			}
			if scenario == "delete" && changed || action == "download" && scenario != "duplicate" && (!changed || scenario == "missing download") {
				fmt.Fprint(w, `{"data":[]}`)
				return
			}
			size := 100
			if scenario == "stale" && prompts.Load() > 0 {
				size++
			}
			fmt.Fprintf(w, `{"data":[{"volid":%q,"size":%d,"ctime":123}]}`, image, size)
		case prefix + "/aplinfo":
			source := "https://download.proxmox.com/images"
			if scenario == "third party" {
				source = "https://other.invalid"
			}
			fmt.Fprintf(w, `{"data":[{"template":%q,"source":%q,"type":"lxc","size":100},{"template":"private.tar.gz","source":"https://other.invalid","type":"lxc"}]}`, debianImage, source)
		case base + "/status/current":
			fmt.Fprintf(w, `{"data":{"vmid":220,"name":"demo","status":%q,"ha":{"managed":0}}}`, status)
		case base + "/config":
			fmt.Fprintf(w, `{"data":{"digest":"private","hostname":"demo","template":%t,"protection":%t,"cores":2,"memory":512,"unprivileged":1,"rootfs":"local:root,size=8G"}}`, converted && scenario != "wrong config", scenario == "protected")
		case base + "/snapshot":
			extra := ""
			if scenario == "dependency" {
				extra = `,{"name":"base","snaptime":100}`
			}
			fmt.Fprintf(w, `{"data":[{"name":"current","running":false,"digest":"private"}%s]}`, extra)
		case prefix + "/tasks/" + task + "/status":
			fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":%q,"type":%q,"user":"test@pve","status":"stopped","exitstatus":"OK"}}`, task, id, kind)
		default:
			t.Errorf("unexpected GET %s", route)
			w.WriteHeader(400)
		}
	}))
}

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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const oldArchive = "vault:backup/vzdump-lxc-220-2026_12_24-01_02_03.tar.zst"
const newArchive = "vault:backup/vzdump-lxc-220-2026_12_25-01_02_03.tar.zst"

func TestBackup(t *testing.T) {
	if testing.Short() {
		t.Skip("uses a local HTTPS server")
	}
	t.Run("shared archive task", func(t *testing.T) {
		const upid = "UPID:a:00000001:00000002:67000000:imgdel:220@vault:test@pve!id:"
		var reads atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api2/json/cluster/resources":
				fmt.Fprint(w, `{"data":[{"type":"lxc","vmid":220,"node":"b","pool":"lab","status":"stopped"}]}`)
			case "/api2/json/nodes/a/tasks/" + upid + "/status":
				reads.Add(1)
				fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":"220@vault","type":"imgdel","user":"test@pve","status":"stopped","exitstatus":"OK"}}`, upid)
			default:
				t.Errorf("unexpected path %s", r.URL.Path)
			}
		}))
		defer srv.Close()
		c := connection{URL: testEndpoint(t, srv.URL), Token: "test@pve!id=secret", CAFile: testCA(t, srv), Storages: allowlist{"vault"}, Pools: allowlist{"lab"}}
		for _, allowed := range []bool{true, false} {
			if !allowed {
				c.Pools = nil
				c.Storages = allowlist{"other"}
			}
			client := connect(t, config{Mode: "readonly", Connections: map[string]connection{"lab": c}})
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "task_get", Arguments: map[string]string{"node": "a", "task_id": upid}})
			if err != nil || result.IsError == allowed || reads.Load() != 1 {
				t.Fatalf("allowed=%t, result=%v, err=%v", allowed, result, err)
			}
		}
	})
	const list = `"action":"list","storage":"vault"`
	const create = `"action":"create","id":220,"storage":"vault"`
	const restore = `"action":"restore","storage":"ssd","backup":"` + oldArchive + `"`
	const replace = restore + `,"vmid":220,"overwrite":true`
	const remove = `"action":"delete","backup":"` + oldArchive + `"`
	for _, tc := range []struct {
		name, args, status string
		writes, prompts    int32
	}{
		{"list", list, "completed", 0, 0},
		{"by name", `"action":"list","name":"demo"`, "completed", 0, 0},
		{"hidden", list, "completed", 0, 0},
		{"preview", create + `,"dry_run":true`, "preview", 0, 0},
		{"create", create, "completed", 1, 0},
		{"ambiguous", create, "partial", 1, 0},
		{"invalid mode", create + `,"mode":"stop"`, "", 0, 0},
		{"missing", strings.Replace(restore, oldArchive, newArchive, 1), "", 0, 0},
		{"default", restore, "completed", 1, 0},
		{"delayed", restore, "completed", 1, 0},
		{"unknown pool", restore + `,"pool":"missing","dry_run":true`, "", 0, 0},
		{"explicit", restore + `,"vmid":221`, "completed", 1, 0},
		{"overwrite missing id", restore + `,"overwrite":true`, "", 0, 0},
		{"occupied", restore + `,"vmid":220`, "", 0, 0},
		{"protected", replace, "", 0, 0},
		{"policy protected", replace, "", 0, 0},
		{"running", replace, "", 0, 0},
		{"managed", replace, "", 0, 0},
		{"decline", replace, "", 0, 1},
		{"stale", replace, "", 0, 1},
		{"uid mismatch", replace, "", 0, 0},
		{"uid changed", replace, "partial", 1, 1},
		{"pending memory", restore, "partial", 1, 0},
		{"duplicate mac", restore, "partial", 1, 0},
		{"network", restore, "completed", 1, 0},
		{"replace", replace, "completed", 1, 1},
		{"failed", restore, "failed", 1, 0},
		{"wrong name", restore, "partial", 1, 0},
		{"wrong store", restore, "partial", 1, 0},
		{"wrong id", restore, "partial", 1, 0},
		{"denied allocation", restore, "", 0, 0},
		{"unsafe config", restore, "", 0, 0},
		{"protected archive", remove, "", 0, 0},
		{"cancel", remove, "", 0, 1},
		{"delete", remove, "completed", 1, 1},
		{"still present", remove, "partial", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args map[string]any
			if err := json.Unmarshal([]byte("{"+tc.args+"}"), &args); err != nil {
				t.Fatal(err)
			}
			var writes, prompts atomic.Int32
			srv := backupFixture(t, tc.name, args, &writes, &prompts)
			defer srv.Close()
			c := connection{URL: testEndpoint(t, srv.URL), Token: "test@pve!id=secret", CAFile: testCA(t, srv), Storages: allowlist{"vault", "ssd"}, Limits: limits{Memory: 1024, Disk: 20}}
			if tc.name == "policy protected" {
				c.Protected = []int64{220}
			}
			if tc.name == "hidden" {
				c.Pools = allowlist{"other"}
			}
			cfg := config{Mode: "safe", Connections: map[string]connection{"lab": c}}
			if args["action"] == "list" {
				cfg.Mode = "readonly"
			}
			server, closeServer, err := newServer(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer closeServer()
			session := testSession(t, server, &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				prompts.Add(1)
				if writes.Load() != 0 || !strings.Contains(r.Params.Message, oldArchive) || !strings.Contains(r.Params.Message, "permanently") {
					t.Errorf("invalid prompt %q", r.Params.Message)
				}
				if tc.name == "decline" || tc.name == "cancel" {
					return &mcp.ElicitResult{Action: tc.name}, nil
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"approve": true}}, nil
			}}, nil)
			result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: "lxc_backup", Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(result.StructuredContent)
			var out backupResult
			if json.Unmarshal(raw, &out) != nil || out.Status != tc.status || writes.Load() != tc.writes || prompts.Load() != tc.prompts || result.IsError != (tc.status == "" || tc.status == "failed" || tc.status == "partial") || strings.Contains(string(raw), "private") {
				t.Fatalf("writes=%d prompts=%d result=%s %v", writes.Load(), prompts.Load(), raw, result.Content)
			}
			switch tc.name {
			case "list", "by name":
				if out.Items == nil || len(*out.Items) != 1 || (*out.Items)[0].Backup != oldArchive {
					t.Fatal(string(raw))
				}
			case "hidden":
				if out.Items == nil || len(*out.Items) != 0 {
					t.Fatal(string(raw))
				}
			case "preview", "create", "ambiguous":
				if len(out.Excluded) != 1 || out.Excluded[0] != "mp0" || tc.name == "create" && out.Backup != newArchive {
					t.Fatal(string(raw))
				}
			case "default", "explicit", "delayed":
				if out.ID != 221 || out.Power != "stopped" || out.Backup != oldArchive {
					t.Fatal(string(raw))
				}
			case "replace":
				if out.ID != 220 || out.Power != "stopped" {
					t.Fatal(string(raw))
				}
			case "delete":
				if !out.Removed || out.Backup != oldArchive {
					t.Fatal(string(raw))
				}
			}
		})
	}
}

func backupFixture(t *testing.T, scenario string, args map[string]any, writes, prompts *atomic.Int32) *httptest.Server {
	const prefix = "/nodes/a"
	const vault = prefix + "/storage/vault/content"
	kind, id, path, method := "vzrestore", "221", prefix+"/lxc", "POST"
	if args["overwrite"] == true {
		id = "220"
	}
	switch args["action"] {
	case "create":
		kind, id, path = "vzdump", "220", prefix+"/vzdump"
	case "delete":
		kind, id, path, method = "imgdel", "220@vault", vault+"/"+oldArchive, "DELETE"
	}
	task := "UPID:a:00000001:00000002:67000000:" + kind + ":" + id + ":test@pve!id:"
	var reads atomic.Int32
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := strings.TrimPrefix(r.URL.Path, "/api2/json")
		if r.Method != "GET" {
			writes.Add(1)
			if r.Method != method || route != path || r.ParseForm() != nil {
				t.Errorf("unexpected mutation %s %s", r.Method, route)
			}
			f := r.Form
			switch kind {
			case "vzdump":
				if f.Get("vmid") != "220" || f.Get("storage") != "vault" || f.Get("compress") != "zstd" || f.Get("mode") != "snapshot" || f.Get("remove") != "0" {
					t.Errorf("bad backup %v", f)
				}
			case "vzrestore":
				if f.Get("vmid") != id || f.Get("ostemplate") != oldArchive || f.Get("restore") != "1" || f.Get("unique") != "1" || f.Get("storage") != "ssd" || f.Has("start") || f.Has("force") != (args["overwrite"] == true) {
					t.Errorf("bad restore %v", f)
				}
			}
			fmt.Fprintf(w, `{"data":%q}`, task)
			return
		}
		changed := writes.Load() > 0
		guest, name, status := "220", "demo", "stopped"
		if scenario == "running" {
			status = "running"
		}
		if changed && kind == "vzrestore" {
			guest, name = id, "saved"
			if scenario == "wrong id" {
				guest = "222"
			}
			if scenario == "wrong name" {
				name = "other"
			}
		}
		switch route {
		case "/pools":
			fmt.Fprint(w, `{"data":[]}`)
		case "/cluster/resources":
			if changed && scenario == "delayed" && reads.Add(1) == 1 {
				guest = "220"
			}
			fmt.Fprintf(w, `{"data":[{"type":"lxc","vmid":%s,"name":%q,"node":"a","status":%q}]}`, guest, name, status)
		case "/cluster/nextid":
			if r.URL.Query().Get("vmid") == "220" {
				http.Error(w, "occupied", 400)
				return
			}
			fmt.Fprint(w, `{"data":"221"}`)
		case "/nodes":
			fmt.Fprint(w, `{"data":[{"node":"a","status":"online","maxcpu":4,"maxmem":8589934592,"mem":0}]}`)
		case prefix + "/network":
			fmt.Fprint(w, `{"data":[{"iface":"vmbr0","type":"bridge","active":1}]}`)
		case prefix + "/storage":
			fmt.Fprint(w, `{"data":[{"storage":"ssd","content":"rootdir","active":1,"enabled":1,"avail":34359738368},{"storage":"vault","content":"backup","active":1,"enabled":1,"avail":34359738368}]}`)
		case vault:
			rows := []map[string]any{}
			if !(changed && scenario == "delete") {
				rows = append(rows, map[string]any{"volid": oldArchive, "vmid": 220, "size": 65536, "ctime": 123, "protected": scenario == "protected archive", "notes": "private"})
			}
			rows = append(rows, map[string]any{"volid": "vault:backup/vzdump-qemu-220-2026_12_24-01_02_03.vma.zst"})
			if changed && kind == "vzdump" {
				rows = append(rows, map[string]any{"volid": newArchive, "vmid": 220, "size": 65536, "ctime": 124})
				if scenario == "ambiguous" {
					rows = append(rows, map[string]any{"volid": strings.Replace(newArchive, "25-", "26-", 1), "vmid": 220, "size": 10, "ctime": 125})
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"data": rows})
		case prefix + "/vzdump/extractconfig":
			if r.URL.Query().Get("volume") != oldArchive {
				t.Error("wrong backup")
			}
			text := "# private\nhostname: saved\nmemory: 512\ncores: 2\nunprivileged: 1\nrootfs: origin:root,size=8G\n"
			if scenario == "uid mismatch" {
				text += "meta: uid=other\n"
			}
			if scenario == "duplicate mac" || scenario == "network" {
				text += "net0: name=eth0,bridge=vmbr0,hwaddr=AA:BB:CC:DD:EE:FF\n"
			}
			if scenario == "denied allocation" {
				text = strings.Replace(text, "512", "4096", 1)
			}
			if scenario == "unsafe config" {
				text += "mp0: /host,mp=/data\n"
			}
			if scenario == "stale" && prompts.Load() > 0 {
				text += "tags: new\n"
			}
			fmt.Fprintf(w, `{"data":%q}`, text)
		case prefix + "/lxc/" + guest + "/status/current":
			fmt.Fprintf(w, `{"data":{"vmid":%s,"name":%q,"status":%q,"ha":{"managed":%t},"uid":"guest-%t"}}`, guest, name, status, scenario == "managed", changed && scenario == "uid changed")
		case prefix + "/lxc/" + guest + "/config":
			root := "ssd:root,size=8G"
			if scenario == "wrong store" {
				root = "other:root,size=8G"
			}
			cfg := map[string]any{"digest": "private", "hostname": name, "cores": 2, "memory": 512, "unprivileged": 1, "rootfs": root, "protection": scenario == "protected"}
			if scenario == "pending memory" && r.URL.Query().Get("current") == "" {
				cfg["memory"] = 1024
			}
			if scenario == "duplicate mac" {
				cfg["net0"] = "name=eth0,bridge=vmbr0,hwaddr=AA:BB:CC:DD:EE:FF"
			}
			if scenario == "network" {
				cfg["net0"] = "name=eth0,bridge=vmbr0,hwaddr=AA:BB:CC:DD:EE:00"
			}
			if kind == "vzdump" {
				cfg["mp0"] = "ssd:data,size=4G,mp=/data,backup=0"
			}
			json.NewEncoder(w).Encode(map[string]any{"data": cfg})
		case prefix + "/tasks/" + task + "/status":
			exit := "OK"
			if scenario == "failed" {
				exit = "private"
			}
			fmt.Fprintf(w, `{"data":{"node":"a","upid":%q,"id":%q,"type":%q,"user":"test@pve","status":"stopped","exitstatus":%q}}`, task, id, kind, exit)
		default:
			t.Errorf("unexpected GET %s", route)
			w.WriteHeader(400)
		}
	}))
}

func TestBackupOwner(t *testing.T) {
	for name, want := range map[string]int64{
		oldArchive:                               220,
		"pbs:backup/ct/231/2026-03-01T10:20:30Z": 231,
		"pbs:backup/vm/231/2026-03-01T10:20:30Z": 0,
		oldArchive + ".notes":                    0,
		"vault:backup/../" + oldArchive:          0,
	} {
		if got := backupOwner(name); got != want {
			t.Errorf("%s owner=%d, want %d", name, got, want)
		}
	}
}

func TestRestoreHint(t *testing.T) {
	tool, err := groupDefinition[backupArgs](config{Mode: "full", DisabledTools: []string{"lxc_backup.delete"}}, "lxc_backup", backupActions)
	if err != nil || tool == nil || !value(tool.Annotations.DestructiveHint, false) {
		t.Fatal("restore can overwrite a stopped guest")
	}
}

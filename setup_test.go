package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestDoctor(t *testing.T) {
	if testing.Short() {
		t.Skip("uses local HTTPS")
	}
	for _, tc := range []struct {
		name   string
		status int
		want   string
		ok     bool
	}{
		{"success", 200, "rootfs=true", true}, {"missing", 200, "VM.Audit", false}, {"invalid", 401, "token", false}, {"denied", 403, "permissions", false}, {"untrusted", 200, "TLS", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.Header.Get("Authorization") != "PVEAPIToken=test@pve!id=secret" {
					t.Error("wrong request")
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api2/json/access/permissions":
					if tc.status != 200 {
						w.WriteHeader(tc.status)
						fmt.Fprint(w, `{"message":"secret"}`)
						return
					}
					if tc.name == "missing" {
						fmt.Fprint(w, `{"data":{"/":{"Sys.Audit":1}}}`)
						return
					}
					fmt.Fprint(w, `{"data":{"/":{"Sys.Audit":1,"VM.Audit":0,"Datastore.Audit":1}}}`)
				case "/api2/json/nodes":
					fmt.Fprint(w, `{"data":[{"node":"a","status":"online"}]}`)
				case "/api2/json/nodes/a/version":
					fmt.Fprint(w, `{"data":{"version":"9.3.1"}}`)
				case "/api2/json/nodes/a/storage":
					fmt.Fprint(w, `{"data":[{"storage":"ssd","content":"rootdir,vztmpl","type":"dir","active":1,"enabled":1,"avail":4096}]}`)
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			}))
			defer srv.Close()
			ca := testCA(t, srv)
			if tc.name == "untrusted" {
				ca = ""
			}
			path := configFile(t, fmt.Sprintf("connections: {lab: {url: %q, ca_file: %q, token: test@pve!id=secret, bridges: [], pools: []}}", srv.URL, ca))
			var out bytes.Buffer
			err := run(t.Context(), []string{"doctor", "--config", path}, &out)
			report := out.String() + fmt.Sprint(err)
			if (err == nil) != tc.ok || !strings.Contains(report, tc.want) || strings.Contains(report, "secret") {
				t.Fatalf("unexpected report %s", report)
			}
		})
	}
}

func TestRegistration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	original := `{"editor":9007199254740993,"servers":{"other":{"env":{"KEY":"private"}}}}`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	client := editor{"VS Code", path, "servers"}
	entry := map[string]any{"type": "stdio", "command": "example"}
	attempt := func(answer string) string {
		t.Helper()
		var out bytes.Buffer
		if err := register(client, entry, bufio.NewReader(strings.NewReader(answer)), &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "private") {
			t.Fatal("exposed other settings")
		}
		return out.String()
	}
	read := func() string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if !strings.Contains(attempt(""), "merge manually") || read() != original {
		t.Fatal("missing fallback on EOF")
	}
	if !strings.Contains(attempt("n\n"), name) || read() != original {
		t.Fatal("decline modified file or no diff")
	}
	attempt("yes\n")
	updated := read()
	if !json.Valid([]byte(updated)) || !strings.Contains(updated, name) || !strings.Contains(updated, "private") || !strings.Contains(updated, "9007199254740993") {
		t.Fatal("lost unrelated settings")
	}
	if !strings.Contains(attempt("yes\n"), "already") || read() != updated {
		t.Fatal("not idempotent")
	}
	for _, bad := range []string{`{"servers":{"proxmox-lxc-mcp":{"command":"private"}}}`, `{"servers":{},"servers":{}}`, `{// comment
 }`} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(attempt("yes\n"), name) || read() != bad {
			t.Fatal("expected manual fallback")
		}
	}
}

func TestClientProfiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", home)
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("PROXMOX_TOKEN", "user@pve!id=secret")
	dir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := setup(config{}, "", strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "${env:PROXMOX_TOKEN}") || strings.Contains(out.String(), "secret") {
		t.Fatal("missing or unsafe fallback")
	}
	code := filepath.Join(dir, "Code", "User", "mcp.json")
	cursor := filepath.Join(home, ".cursor", "mcp.json")
	for _, path := range []string{code, cursor} {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
	}
	out.Reset()
	if err := setup(config{}, "example.yaml", strings.NewReader("n\nyes\n"), &out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(code); !os.IsNotExist(err) {
		t.Fatal("VS Code profile changed")
	}
	if err := os.Remove(cursor); err != nil {
		t.Fatal("missed second registration")
	}
	if err := setup(config{}, "example.yaml", strings.NewReader("yes\nn\n"), &out); err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs("example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(code)
	var profile struct {
		Servers map[string]struct {
			Command string
			Args    []string
		}
	}
	if err != nil || json.Unmarshal(data, &profile) != nil || !filepath.IsAbs(profile.Servers[name].Command) || !slices.Equal(profile.Servers[name].Args, []string{"serve", "--config", abs}) {
		t.Fatal("invalid stdio registration")
	}
	if _, err := os.Stat(cursor); !os.IsNotExist(err) {
		t.Fatal("cursor profile changed")
	}
	cfg := config{HTTP: &httpConfig{Listen: "127.0.0.1:8080", Clients: map[string]httpClient{"reader": {Token: readerKey}}}}
	out.Reset()
	if err := setup(cfg, "server.yaml", strings.NewReader("yes\n"), &out); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(cursor)
	var remote struct {
		MCPServers map[string]struct {
			URL     string
			Headers map[string]string
		}
	}
	if err != nil || json.Unmarshal(data, &remote) != nil || remote.MCPServers[name].URL != "http://127.0.0.1:8080/mcp" || remote.MCPServers[name].Headers["Authorization"] != "Bearer ${env:PROXMOX_MCP_TOKEN}" || strings.Contains(out.String()+string(data), readerKey) {
		t.Fatal("invalid HTTP registration")
	}
	cfg.HTTP.TLSCert = "cert.pem"
	entry, err := clientEntry(cfg, "server.yaml")
	if err != nil || entry["url"] != "${env:PROXMOX_MCP_URL}" {
		t.Fatal("expected external URL placeholder")
	}
}

func TestSetupPaths(t *testing.T) {
	cfg := config{Connections: map[string]connection{"lab": {CAFile: "relative.pem"}}}
	if _, err := clientEntry(cfg, "config.yaml"); err == nil {
		t.Error("accepted relative CA file")
	}
	cfg.Connections = nil
	cfg.Audit.Destination = "relative.jsonl"
	if _, err := clientEntry(cfg, "config.yaml"); err == nil {
		t.Error("accepted relative audit path")
	}
}

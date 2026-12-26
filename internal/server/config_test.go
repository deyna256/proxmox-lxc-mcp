package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func configFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConnections(t *testing.T) {
	t.Setenv("PROXMOX_URL", "https://pve.example:8006")
	t.Setenv("PROXMOX_TOKEN", "user@pve!test=secret")
	c, err := loadConfig("")
	if err != nil || c.Mode != "readonly" || c.Connections["default"].URL != (endpoint{"pve.example", 8006}) {
		t.Fatalf("default connection: %v", err)
	}
	cfg := `connections:
  lab:
    url: https://pve.example
    token: "${PROXMOX_TOKEN}"
    nodes: []
`
	c, err = loadConfig(configFile(t, cfg))
	if err != nil || len(c.Connections) != 1 || c.Connections["lab"].URL.port != 443 || !c.Connections["lab"].Nodes.deniesAll() {
		t.Fatalf("explicit connection: %v", err)
	}
	for _, bad := range []string{
		cfg + "    unknown: secret\n", cfg + "---\n{}\n", cfg + "mode: unknown\n", cfg + "    pools: null\n",
		strings.Replace(cfg, "https:", "http:", 1), strings.Replace(cfg, "pve.example", "user:secret@host", 1),
		strings.Replace(cfg, "PROXMOX_TOKEN", "UNSET_TEST_VAR", 1), strings.Replace(cfg, "[]", "[bad, bad]", 1),
		"connections: {}", "connections: {lab: {token: secret}}", "connections: {lab: {url: 'https://host', token: 'bad secret'}}",
	} {
		if _, err := loadConfig(configFile(t, bad)); err == nil || strings.Contains(err.Error(), "secret") {
			t.Errorf("invalid configuration accepted or leaked: %v", err)
		}
	}
	t.Setenv("PROXMOX_TOKEN", "")
	if _, err := loadConfig(""); err == nil {
		t.Fatal("missing token accepted")
	}
}

func TestYAMLTypes(t *testing.T) {
	const base = "connections:\n  lab:\n    url: https://pve.example\n    token: user@pve!test=secret\n"
	for _, field := range []string{
		"    nodes: [false, 1]", "    bridges: [1]", "    pools: [true]", "    storages: [null]",
		"presets: {dev: {os: debian-13, cores: 1.5}}",
		"presets: {dev: {os: debian-13, memory: 512.0}}",
		"presets: {dev: {os: debian-13, disk: 0.1}}",
	} {
		if _, err := loadConfig(configFile(t, base+field)); err == nil {
			t.Errorf("accepted %s", field)
		}
	}
	cfg, err := loadConfig(configFile(t, base+"    nodes: ['false', '1']\npresets: {dev: {os: debian-13, cores: 2, memory: 512, disk: 8}}"))
	if err != nil || cfg.Presets["dev"].Cores != 2 || len(cfg.Connections["lab"].Nodes) != 2 {
		t.Fatalf("valid configuration: %v", err)
	}
}

func TestAllowlist(t *testing.T) {
	for _, tc := range []struct {
		list              allowlist
		denyAll, allowPVE bool
	}{
		{nil, false, true},
		{allowlist{}, true, false},
		{allowlist{"pve"}, false, true},
		{allowlist{"other"}, false, false},
	} {
		if tc.list.deniesAll() != tc.denyAll || tc.list.allows("pve") != tc.allowPVE {
			t.Errorf("unexpected access for %#v", tc.list)
		}
	}
}

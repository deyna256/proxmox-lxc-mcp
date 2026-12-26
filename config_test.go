package main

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
	if err != nil || c.Mode != "readonly" || c.Connections["default"].URL != "https://pve.example:8006" {
		t.Fatalf("default connection: %v", err)
	}
	cfg := `connections:
  lab:
    url: https://pve.example
    token: "${PROXMOX_TOKEN}"
    nodes: []
`
	c, err = loadConfig(configFile(t, cfg))
	if err != nil || len(c.Connections) != 1 || c.Connections["lab"].Nodes == nil {
		t.Fatalf("explicit connection: %v", err)
	}
	for _, bad := range []string{
		cfg + "    unknown: secret\n", cfg + "---\n{}\n", cfg + "mode: full\n", cfg + "    pools: null\n",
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

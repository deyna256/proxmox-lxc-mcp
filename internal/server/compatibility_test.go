package server

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/deyna256/proxmox-lxc-mcp/internal/policy"
)

func TestV010Contract(t *testing.T) {
	const base = "testdata/v0.1.0/"
	t.Setenv("PVE_LAB_TOKEN", "test@pve!id=fixture")
	cfg, err := loadConfig(base + "config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Connections["lab"]
	if cfg.Mode != "full" || cfg.Transport != "stdio" || c.Token != "test@pve!id=fixture" {
		t.Fatal("unexpected mode, transport or token resolution")
	}
	scope := policy.Scope{
		Nodes: policy.Allowlist{"pve1"}, Storages: policy.Allowlist{"local", "local-lvm"},
		Bridges: policy.Allowlist{"vmbr1"}, Pools: policy.Allowlist{"lab"},
		Protected: []int64{100, 101},
		Limits:    policy.Limits{Cores: 8, Memory: 16384, Disk: 128},
	}
	if !reflect.DeepEqual(c.Scope, scope) {
		t.Fatalf("v0.1.0 resource scope changed: %+v", c.Scope)
	}
	if !slices.Equal(cfg.ConfirmActions, []string{"lxc_create"}) || cfg.Audit.Destination != "stderr" {
		t.Fatal("v0.1.0 approval or audit settings changed")
	}
	dev := preset{OS: "debian-13", Cores: 2, Memory: 4096, Disk: 24}
	defaults := preset{Pool: "lab", Storage: "local-lvm", TemplateStorage: "local"}
	if cfg.Presets["dev"] != dev || c.Defaults != defaults || c.AutoDownload == nil || !*c.AutoDownload {
		t.Fatal("v0.1.0 resource settings changed")
	}

	raw, err := os.ReadFile(base + "tools.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	tools, err := connect(t, cfg).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tools.Tools) != len(want)+4 {
		t.Fatalf("got %d tools, want %d", len(tools.Tools), len(want)+4)
	}
	for _, tool := range tools.Tools {
		if _, historical := want[tool.Name]; !historical {
			if !slices.Contains([]string{"node_status", "node_metrics", "lxc_status", "lxc_metrics"}, tool.Name) {
				t.Errorf("unexpected added tool %s", tool.Name)
			}
			continue
		}
		for key, schema := range map[string]any{"inputSchema": tool.InputSchema, "outputSchema": tool.OutputSchema} {
			if !reflect.DeepEqual(schema, want[tool.Name][key]) {
				t.Errorf("%s: %s differs from v0.1.0", tool.Name, key)
			}
		}
	}
}
